package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"github.com/jonas/go_api/internal/alexa"
	"github.com/jonas/go_api/internal/auth"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // time zones also in the minimal Docker image (TZ=Europe/Stockholm)

	"github.com/jonas/go_api/internal/color"
	"github.com/jonas/go_api/internal/config"
	"github.com/jonas/go_api/internal/control"
	"github.com/jonas/go_api/internal/db"
	"github.com/jonas/go_api/internal/govee"
	"github.com/jonas/go_api/internal/handlers"
	"github.com/jonas/go_api/internal/jobs"
	"github.com/jonas/go_api/internal/plugs"
	"github.com/jonas/go_api/internal/plugsync"
	"github.com/jonas/go_api/internal/server"
	"github.com/jonas/go_api/internal/store"
	"github.com/jonas/go_api/internal/tuyacloud"
)

func main() {
	logger := log.New(os.Stdout, "", log.Ltime)
	warn := func(format string, args ...any) { logger.Printf(" %s", color.Yellow(fmt.Sprintf(format, args...))) }
	fatal := func(format string, args ...any) {
		logger.Fatalf(" %s", color.Red(fmt.Sprintf(format, args...)))
	}
	cfg := config.Load()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Database (tables are created/updated automatically)
	openCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	database, err := db.Open(openCtx, cfg.DB)
	cancel()
	if err != nil {
		fatal("Databas: %v", err)
	}
	defer database.Close()
	st := store.New(database)
	logger.Printf(" Databas: %s på %s:%s", color.Bold(cfg.DB.Name), cfg.DB.Host, cfg.DB.Port)

	if active, _, err := st.CountClients(ctx); err == nil && active == 0 {
		warn("Inga API-nycklar – skyddade routes svarar 401. Skapa en med: go run ./cmd/apikey create -name <namn>")
	}

	switch {
	case cfg.PlaceErr != nil:
		warn("%v – scheman efter solen är avstängda", cfg.PlaceErr)
	case cfg.Place != nil:
		logger.Printf(" Position %.4f, %.4f (solens tider loggas varje dag)", cfg.Place.Lat, cfg.Place.Lon)
	default:
		warn("LATITUDE/LONGITUDE saknas i .env – scheman efter solen fungerar inte")
	}

	// Plugs, controller and background jobs
	registry := &plugs.Registry{}
	controller := &control.Controller{Events: st, Log: logger}
	lastPlugErrs := ""
	runner := &jobs.Runner{
		Store: st, Registry: registry, Controller: controller, Log: logger, Loc: time.Local, Place: cfg.Place,
		PollInterval: cfg.PollInterval, Retention: cfg.Retention, ReloadEvery: 30 * time.Second,
		OnPlugsLoaded: func(errs []error) {
			var msgs []string
			for _, e := range errs {
				msgs = append(msgs, e.Error())
			}
			if joined := strings.Join(msgs, "\n"); joined != lastPlugErrs { // log only changes
				lastPlugErrs = joined
				for _, m := range msgs {
					warn("%s – hoppas över", m)
				}
			}
		},
	}
	// The Tuya cloud: the sync, sensors and IR devices (TV ...) use it.
	var cloud *tuyacloud.Client
	if cfg.Tuya.Enabled() {
		c, err := tuyacloud.New(cfg.Tuya.Region, cfg.Tuya.AccessID, cfg.Tuya.AccessSecret)
		if err != nil {
			warn("Tuya: %v – automatisk synk av uttag och IR-apparater är avstängda", err)
		} else {
			cloud = c
			controller.IR = cloud
		}
	}
	// Keep plugs in step with the Tuya account: plugs added in the app show up by themselves.
	switch {
	case !cfg.Tuya.Enabled():
		warn("TUYA_ACCESS_ID/TUYA_ACCESS_SECRET saknas – nya uttag från Tuya-appen läggs inte till automatiskt")
	case cfg.LANErr != nil:
		warn("%v – automatisk synk av uttag är avstängd", cfg.LANErr)
	case cloud != nil:
		runner.Syncer = &plugsync.Syncer{
			Cloud: cloud, Store: st, DeviceHint: cfg.Tuya.DeviceHint, Subnets: cfg.LANSubnets,
			Listen: 3 * time.Second,
			Reachable: func(ctx context.Context, deviceID string) bool {
				for _, p := range registry.List() {
					if p.DeviceID() == deviceID {
						cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
						defer cancel()
						_, err := p.Status(cctx)
						return err == nil
					}
				}
				return false // not loaded (e.g. no IP yet)
			},
			CloudOnline: registry.SetCloudOnline,
		}
		runner.SyncEvery = cfg.SyncInterval
		if cfg.SyncInterval > 0 {
			logger.Printf(" Synkar uttag och sensorer från Tuya-appen var %s", cfg.SyncInterval)
		}
		runner.Sensors = &jobs.SensorPoller{
			Store: st, Cloud: cloud, Hint: cfg.Tuya.DeviceHint, Log: logger, Retention: cfg.SensorRetention,
		}
		runner.SensorEvery = cfg.SensorInterval
		if cfg.SensorInterval > 0 {
			logger.Printf(" Läser sensorer (t.ex. termometrar) från Tuya-molnet var %s", cfg.SensorInterval)
		}
	}

	// Govee: lights from the Govee Home app (e.g. a light strip behind the TV).
	if cfg.GoveeAPIKey != "" {
		gc := govee.New(cfg.GoveeAPIKey)
		controller.Lights = gc
		runner.Lights = &jobs.LightSync{Govee: gc, Store: st, Log: logger}
		runner.LightSyncEvery = 10 * time.Minute
		logger.Printf(" Lampor från Govee-appen hämtas var %s", runner.LightSyncEvery)
	}

	// A plug that stops answering may have a new IP address (e.g. after a router restart):
	// look for it right away instead of at the next sync.
	registry.OnOffline = func(p *plugs.Plug) {
		logger.Printf(" %s", color.Yellow(fmt.Sprintf("Uttag %d (%s) svarar inte – letar efter det på nätverket", p.Num, p.Name)))
		runner.SyncSoon(ctx)
	}

	if err := runner.ReloadPlugs(ctx); err != nil {
		fatal("Kunde inte läsa uttag: %v", err)
	}
	for _, p := range registry.List() {
		logger.Printf(" Uttag %d: %s (%s, v%s)", p.Num, color.Bold(p.Name), p.IP, p.Version)
	}
	if len(registry.List()) == 0 {
		warn("Inga uttag i databasen än – lägg till dem i Tuya-/Smart Life-appen, så hämtas de automatiskt")
	}

	plugsHandler := handlers.Plugs{
		Registry: registry, Control: controller, Store: st, Reload: runner.ReloadPlugs,
		Loc: time.Local, PollInterval: cfg.PollInterval, Place: cfg.Place,
		Sync: runner.SyncNow,
	}
	if runner.Lights != nil {
		plugsHandler.SyncLights = runner.Lights.Sync
	}
	var alexaHandler http.Handler
	if cfg.AlexaSkillID != "" {
		alexaHandler = handlers.Alexa{
			Verifier: &alexa.Verifier{SkillID: cfg.AlexaSkillID, SkipSignature: cfg.AlexaSkipVerify},
			Skill: alexa.Skill{
				Status: alexa.StatusFunc(func(ctx context.Context) error {
					return database.PingContext(ctx) // "online" = the API answers and reaches its database
				}),
				Groups: handlers.AlexaGroups{Plugs: plugsHandler, Log: logger,
					Retry: func(members []control.Member, a plugs.Action, o control.Origin, what string) {
						go runner.RetryLater(ctx, members, a, o, what) // ctx: the server's, not the request's
					}},
			},
			Log: logger,
		}
		logger.Printf(" Alexa-skill aktiv på POST /alexa")
		if cfg.AlexaSkipVerify {
			warn("VARNING: ALEXA_SKIP_VERIFY=true – Amazons signatur kontrolleras inte. Bara för lokal testning, stäng av innan /alexa nås utifrån!")
		}
	}

	if cfg.PrefixErr != nil {
		fatal("%v", cfg.PrefixErr)
	}
	prefixes := cfg.APIPrefixes
	if len(prefixes) == 0 {
		prefixes = []string{server.Prefix, server.LegacyPrefix}
	}
	srv := server.New(":"+cfg.Port, logger, store.Tokens{Store: st}, plugsHandler, handlers.Auth{Store: st, Limiter: auth.NewLoginLimiter(10, 15*time.Minute)},
		server.Options{CORSOrigins: cfg.CORSOrigins, Alexa: alexaHandler, Prefixes: prefixes})
	if users, err := st.ListUsers(ctx); err == nil {
		if len(users) == 0 {
			logger.Printf(" Inga användare för frontend-appen än – skapa en med: npm run user -- create -email <e-post>")
		} else {
			logger.Printf(" Användare för frontend-appen: %d", len(users))
		}
	}
	if len(cfg.CORSOrigins) > 0 {
		logger.Printf(" Frontend får anropa API:t från: %s", strings.Join(cfg.CORSOrigins, ", "))
	}

	scheme := "http"
	if cfg.TLS() {
		// Load the certificate up front so a bad cert fails before we report "started".
		cert, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
		if err != nil {
			fatal("Kunde inte läsa TLS-certifikat: %v", err)
		}
		srv.TLSConfig.Certificates = []tls.Certificate{cert}
		scheme = "https"
	} else {
		warn("Inget TLS-certifikat hittades – kör utan HTTPS. Skapa ett med: make certs")
	}

	// Bind the port first so we only report "started" once it's actually listening.
	ln, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		fatal("Kunde inte starta servern på port %s: %v", cfg.Port, err)
	}
	logger.Printf(" %s %s", color.Green(color.Bold("Go API startat på")),
		color.Cyan(fmt.Sprintf("%s://localhost:%s%s", scheme, cfg.Port, prefixes[0])))
	if len(prefixes) > 1 {
		logger.Printf(" Gamla adresser fungerar också (svarar med Deprecation: true): %s", strings.Join(prefixes[1:], ", "))
	}

	runner.Start(ctx)

	// With HTTPS, plain http:// requests on the same port are redirected to https://.
	var redirect *http.Server
	go func() {
		var err error
		if cfg.TLS() {
			tlsLn, plainLn := server.SplitTLS(ln)
			redirect = server.NewRedirect(logger)
			go func() { _ = redirect.Serve(plainLn) }()
			err = srv.ServeTLS(tlsLn, "", "") // certificate already in srv.TLSConfig
		} else {
			err = srv.Serve(ln)
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			fatal("Servern kraschade: %v", err)
		}
	}()

	<-ctx.Done()
	logger.Println(" " + color.Yellow("Stänger ner..."))

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if redirect != nil {
		_ = redirect.Shutdown(shutdownCtx)
	}
	if err := srv.Shutdown(shutdownCtx); err != nil {
		fatal("Kunde inte stänga ner snyggt: %v", err)
	}
	logger.Println(" " + color.Yellow("Servern stoppad"))
}

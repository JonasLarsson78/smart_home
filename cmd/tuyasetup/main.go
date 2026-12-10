// Command tuyasetup fetches your Tuya devices (id, name, local key) from the Tuya cloud,
// finds their LAN IP and protocol version, and saves them in the database.
// After this the API controls the plugs locally; the cloud is not used at runtime.
//
//	go run ./cmd/tuyasetup            # needs TUYA_ACCESS_ID / TUYA_ACCESS_SECRET in .env
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/jonas/go_api/internal/color"
	"github.com/jonas/go_api/internal/config"
	"github.com/jonas/go_api/internal/db"
	"github.com/jonas/go_api/internal/store"
	"github.com/jonas/go_api/internal/tuya"
	"github.com/jonas/go_api/internal/tuyacloud"
)

// Tuya categories that are plugs/switches with data point 1 = on/off.
var plugCategories = map[string]bool{"cz": true, "pc": true, "kg": true, "tdq": true}

func main() {
	scanFor := flag.Duration("scan", 15*time.Second, "hur länge nätverket söks av")
	dryRun := flag.Bool("dry-run", false, "visa bara, spara inget")
	flag.Parse()

	cfg := config.Load() // also reads .env
	id, secret := os.Getenv("TUYA_ACCESS_ID"), os.Getenv("TUYA_ACCESS_SECRET")
	region := cmpOr(os.Getenv("TUYA_REGION"), "us")
	if id == "" || secret == "" {
		fail("TUYA_ACCESS_ID och TUYA_ACCESS_SECRET måste finnas i .env")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	database, err := db.Open(ctx, cfg.DB)
	if err != nil {
		fail("databas: %v", err)
	}
	defer database.Close()
	st := store.New(database)

	// 1. Cloud: ids, names and local keys
	fmt.Printf("1/3 Hämtar enheter från Tuya-molnet (region %s)...\n", region)
	client, err := tuyacloud.New(region, id, secret)
	if err != nil {
		fail("%v", err)
	}
	devices, err := client.Devices(ctx, os.Getenv("TUYA_DEVICE_ID"))
	if err != nil {
		fail("%v\n\nTips: kontrollera att appkontot är länkat i projektet (Devices → Link App Account)\noch att TUYA_REGION stämmer med projektets Data Center.", err)
	}
	var found []tuyacloud.Device
	for _, d := range devices {
		if plugCategories[d.Category] {
			found = append(found, d)
		} else {
			fmt.Printf("    hoppar över %q (kategori %s, inte ett uttag)\n", d.Name, d.Category)
		}
	}
	if len(found) == 0 {
		fail("hittade inga uttag i kontot (%d enheter totalt)", len(devices))
	}
	fmt.Printf("    hittade %d uttag\n", len(found))

	// 2. LAN: IP addresses and protocol versions
	fmt.Printf("2/3 Söker efter uttagen på nätverket (%s)...\n", *scanFor)
	want := map[string]bool{}
	for _, d := range found {
		want[d.ID] = true
	}
	var mu sync.Mutex
	lan := map[string]tuya.Found{}
	scanCtx, stopScan := context.WithTimeout(ctx, *scanFor)
	err = tuya.Discover(scanCtx, func(f tuya.Found) {
		mu.Lock()
		defer mu.Unlock()
		if want[f.ID] {
			lan[f.ID] = f
			fmt.Printf("    %s på %s (v%s)\n", f.ID, f.IP, f.Version)
			if len(lan) == len(want) {
				stopScan()
			}
		}
	})
	stopScan()
	if err != nil {
		fmt.Println(color.Yellow("    kunde inte lyssna efter enheter: " + err.Error()))
	}

	// Plugs already in the database with an IP but not seen on the LAN: detect the version by trying.
	existing, err := st.ListPlugs(ctx)
	if err != nil {
		fail("%v", err)
	}
	knownIP := map[string]string{}
	for _, p := range existing {
		knownIP[p.DeviceID] = p.IP
	}
	for _, d := range found {
		if _, ok := lan[d.ID]; ok || knownIP[d.ID] == "" {
			continue
		}
		ip := knownIP[d.ID]
		fmt.Printf("    %s: provar protokollversioner mot %s...\n", d.Name, ip)
		dctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		v, err := tuya.DetectVersion(dctx, d.ID, d.LocalKey, ip)
		cancel()
		if err != nil {
			fmt.Println(color.Yellow("    " + err.Error()))
			continue
		}
		lan[d.ID] = tuya.Found{ID: d.ID, IP: ip, Version: v}
	}

	// 3. Save
	fmt.Println("3/3 Sparar i databasen...")
	missing := 0
	for _, d := range found {
		f := lan[d.ID]
		where := fmt.Sprintf("%s, v%s", f.IP, f.Version)
		if f.Version == "" {
			missing++
			where = color.Yellow("inte hittad på nätverket")
		}
		fmt.Printf("    %-25s %s  (%s)\n", d.Name, d.ID, where)
		if *dryRun {
			continue
		}
		// Empty IP/version keep whatever the database already has.
		err := st.UpsertPlug(ctx, store.Plug{Name: d.Name, DeviceID: d.ID, LocalKey: d.LocalKey, IP: f.IP, Version: f.Version})
		if errors.Is(err, store.ErrDuplicate) {
			err = st.UpsertPlug(ctx, store.Plug{Name: d.Name + " (" + d.ID[len(d.ID)-4:] + ")", DeviceID: d.ID, LocalKey: d.LocalKey, IP: f.IP, Version: f.Version})
		}
		if err != nil {
			fail("kunde inte spara %s: %v", d.Name, err)
		}
	}
	if *dryRun {
		fmt.Println("\n(dry-run – inget sparades)")
		return
	}
	fmt.Println()
	fmt.Println(color.Green(fmt.Sprintf("Klart! %d uttag sparade.", len(found))))
	if missing > 0 {
		fmt.Println(color.Yellow(fmt.Sprintf(
			"%d uttag hittades inte på nätverket. Sätt IP:n med\n"+
				"  curl -k -X PATCH -H \"Authorization: Bearer sk_...\" -d '{\"ip\":\"192.168.1.x\"}' https://localhost:8081/plugs/<id>\n"+
				"och kör tuyasetup igen, så provas protokollversionen fram.", missing)))
	}
	fmt.Println("API:t läser in ändringar inom 30 sekunder.")
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func fail(format string, args ...any) {
	fmt.Fprintln(os.Stderr, color.Red("fel: "+fmt.Sprintf(format, args...)))
	os.Exit(1)
}

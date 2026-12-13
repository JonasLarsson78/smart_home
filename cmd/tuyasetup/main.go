// Command tuyasetup fetches your plugs (id, name, local key) from the Tuya account, finds
// them on the network and saves them in the database. The API does the same thing by
// itself every TUYA_SYNC_INTERVAL; this command is for running it right away with output.
//
//	go run ./cmd/tuyasetup            # needs TUYA_ACCESS_ID / TUYA_ACCESS_SECRET in .env
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/jonas/go_api/internal/color"
	"github.com/jonas/go_api/internal/config"
	"github.com/jonas/go_api/internal/db"
	"github.com/jonas/go_api/internal/plugsync"
	"github.com/jonas/go_api/internal/store"
	"github.com/jonas/go_api/internal/tuyacloud"
)

func main() {
	listen := flag.Duration("listen", 10*time.Second, "hur länge man lyssnar efter uttagens sändningar")
	dryRun := flag.Bool("dry-run", false, "visa bara, spara inget")
	flag.Parse()

	cfg := config.Load() // also reads .env
	if !cfg.Tuya.Enabled() {
		fail("TUYA_ACCESS_ID och TUYA_ACCESS_SECRET måste finnas i .env")
	}
	if cfg.LANErr != nil {
		fail("%v", cfg.LANErr)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	database, err := db.Open(ctx, cfg.DB)
	if err != nil {
		fail("databas: %v", err)
	}
	defer database.Close()
	st := store.New(database)

	cloud, err := tuyacloud.New(cfg.Tuya.Region, cfg.Tuya.AccessID, cfg.Tuya.AccessSecret)
	if err != nil {
		fail("%v", err)
	}
	s := &plugsync.Syncer{
		Cloud: cloud, Store: st, DeviceHint: cfg.Tuya.DeviceHint, Subnets: cfg.LANSubnets,
		Listen: *listen, DryRun: *dryRun,
		Progress: func(format string, args ...any) { fmt.Printf(format+"\n", args...) },
	}
	rep, err := s.Sync(ctx)
	if err != nil {
		fail("%v\n\nTips: kontrollera att appkontot är länkat i projektet (Devices → Link App Account)\n"+
			"och att TUYA_REGION stämmer med projektets Data Center.", err)
	}

	fmt.Println()
	for _, name := range rep.Skipped {
		fmt.Printf("  hoppar över %q (varken uttag eller sensor)\n", name)
	}
	for _, p := range rep.Added {
		fmt.Println(color.Green(fmt.Sprintf("  + nytt: %s (%s)", p.Name, where(p))))
	}
	for _, x := range rep.SensorsAdded {
		fmt.Println(color.Green(fmt.Sprintf("  + ny sensor: %s", x.Name)))
	}
	for _, rn := range rep.SensorsRenamed {
		fmt.Println(color.Cyan(fmt.Sprintf("  ~ nytt namn (sensor): %s → %s", rn.From, rn.To)))
	}
	for _, rn := range rep.Renamed {
		fmt.Println(color.Cyan(fmt.Sprintf("  ~ nytt namn: %s → %s", rn.From, rn.To)))
	}
	for _, p := range rep.Updated {
		fmt.Println(color.Cyan(fmt.Sprintf("  ~ uppdaterat: %s (%s)", p.Name, where(p))))
	}
	for _, name := range rep.NotFound {
		fmt.Println(color.Yellow("  ? hittas inte på nätverket: " + name))
	}
	for _, name := range rep.Offline {
		fmt.Println(color.Yellow("  ? offline även i Tuya-appen: " + name))
	}
	if len(rep.Added)+len(rep.Updated)+len(rep.Renamed)+len(rep.SensorsAdded)+len(rep.SensorsRenamed) == 0 {
		fmt.Printf("  inga ändringar – alla %d uttag är redan inlagda\n", rep.Plugs)
	}
	if *dryRun {
		fmt.Println("\n(dry-run – inget sparades)")
		return
	}
	if len(rep.NotFound)+len(rep.Offline) > 0 {
		fmt.Println(color.Yellow("\nKontrollera att uttagen är strömsatta och anslutna till wifi. De sparas ändå\n" +
			"och kommer in i API:t automatiskt när de hittas."))
	}
	fmt.Println("\nAPI:t läser in ändringar inom 30 sekunder.")
}

func where(p store.Plug) string {
	if p.IP == "" {
		return "inte hittat på nätverket än"
	}
	return p.IP + ", v" + p.Version
}

func fail(format string, args ...any) {
	fmt.Fprintln(os.Stderr, color.Red("fel: "+fmt.Sprintf(format, args...)))
	os.Exit(1)
}

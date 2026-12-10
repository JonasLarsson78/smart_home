// Command apikey manages API keys in the database.
//
//	go run ./cmd/apikey create -name client-a
//	go run ./cmd/apikey list
//	go run ./cmd/apikey revoke -id <id>
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"text/tabwriter"
	"time"

	"github.com/jonas/go_api/internal/auth"
	"github.com/jonas/go_api/internal/config"
	"github.com/jonas/go_api/internal/db"
	"github.com/jonas/go_api/internal/store"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	cmd := os.Args[1]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	name := fs.String("name", "", "klientens namn")
	id := fs.String("id", "", "klientens id")
	_ = fs.Parse(os.Args[2:])

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cfg := config.Load()
	database, err := db.Open(ctx, cfg.DB)
	if err != nil {
		exit(err)
	}
	defer database.Close()
	st := store.New(database)

	switch cmd {
	case "create":
		if *name == "" {
			exit(errors.New("-name krävs"))
		}
		err = create(ctx, st, *name)
	case "list":
		err = list(ctx, st)
	case "revoke":
		if *id == "" {
			exit(errors.New("-id krävs"))
		}
		var n string
		if n, err = st.RevokeClient(ctx, *id); err == nil {
			fmt.Printf("Spärrade nyckeln för %q (id %s)\n", n, *id)
		} else if errors.Is(err, store.ErrNotFound) {
			err = fmt.Errorf("hittade ingen nyckel med id %s", *id)
		}
	default:
		usage()
	}
	if err != nil {
		exit(err)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `Användning:
  apikey create -name <namn>   skapa en ny nyckel
  apikey list                  lista nycklar
  apikey revoke -id <id>       spärra en nyckel`)
	os.Exit(2)
}

func exit(err error) {
	fmt.Fprintln(os.Stderr, "fel:", err)
	os.Exit(1)
}

func create(ctx context.Context, st *store.Store, name string) error {
	plain, hash, err := auth.NewAPIKey()
	if err != nil {
		return err
	}
	idBytes := make([]byte, 4)
	if _, err := rand.Read(idBytes); err != nil {
		return err
	}
	c := auth.Client{ID: hex.EncodeToString(idBytes), Name: name, Hash: hash, CreatedAt: time.Now().UTC()}
	if err := st.CreateClient(ctx, c); err != nil {
		return err
	}
	fmt.Printf("Skapade nyckel för %q (id %s)\n\n", name, c.ID)
	fmt.Printf("  %s\n\n", plain)
	fmt.Println("Spara nyckeln nu – den visas bara den här gången och kan inte återskapas.")
	return nil
}

func list(ctx context.Context, st *store.Store) error {
	clients, err := st.ListClients(ctx)
	if err != nil {
		return err
	}
	if len(clients) == 0 {
		fmt.Println("Inga nycklar ännu.")
		return nil
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAMN\tSKAPAD\tSENAST ANVÄND\tSTATUS")
	for _, c := range clients {
		status := "aktiv"
		if c.Revoked {
			status = "spärrad"
		}
		last := "–"
		if c.LastUsedAt != nil {
			last = c.LastUsedAt.Local().Format("2006-01-02 15:04")
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", c.ID, c.Name, c.CreatedAt.Local().Format("2006-01-02 15:04"), last, status)
	}
	return tw.Flush()
}

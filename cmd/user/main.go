// Command user manages the users who can log in to the frontend app.
//
//	go run ./cmd/user create -email jonas@example.com -name Jonas
//	go run ./cmd/user list
//	go run ./cmd/user passwd -email jonas@example.com
//	go run ./cmd/user disable|enable|logout|delete -email jonas@example.com
//
// Passwords are asked for on the terminal (not shown, not stored in the shell history).
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"golang.org/x/term"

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
	email := fs.String("email", "", "användarens e-post")
	name := fs.String("name", "", "namn som visas (valfritt)")
	_ = fs.Parse(os.Args[2:])
	needEmail := func() string {
		e := store.NormalizeEmail(*email)
		if !strings.Contains(e, "@") {
			exit(errors.New("-email krävs (en e-postadress)"))
		}
		return e
	}

	// Ask for passwords before connecting, so typing doesn't eat into the database timeout.
	var hash string
	switch cmd {
	case "create", "passwd":
		needEmail()
		var err error
		if hash, err = askPassword(); err != nil {
			exit(err)
		}
	case "list", "disable", "enable", "logout", "delete":
	default:
		usage()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	database, err := db.Open(ctx, config.Load().DB)
	if err != nil {
		exit(err)
	}
	defer database.Close()
	st := store.New(database)

	if cmd == "list" {
		exitOn(list(ctx, st))
		return
	}
	if cmd == "create" {
		_, err := st.CreateUser(ctx, needEmail(), *name, hash)
		if errors.Is(err, store.ErrDuplicate) {
			err = fmt.Errorf("det finns redan en användare med e-post %s", needEmail())
		}
		exitOn(err)
		fmt.Printf("Skapade %s – logga in i appen med e-post och lösenord.\n", needEmail())
		return
	}

	u, err := st.UserByEmail(ctx, needEmail())
	if errors.Is(err, store.ErrNotFound) {
		exit(fmt.Errorf("hittade ingen användare med e-post %s", needEmail()))
	}
	exitOn(err)
	switch cmd {
	case "passwd":
		exitOn(st.SetUserPassword(ctx, u.ID, hash))
		fmt.Printf("Bytte lösenord för %s och loggade ut alla inloggningar.\n", u.Email)
	case "disable":
		exitOn(st.SetUserDisabled(ctx, u.ID, true))
		fmt.Printf("Spärrade %s och loggade ut alla inloggningar.\n", u.Email)
	case "enable":
		exitOn(st.SetUserDisabled(ctx, u.ID, false))
		fmt.Printf("%s kan logga in igen.\n", u.Email)
	case "logout":
		n, err := st.DeleteUserSessions(ctx, u.ID)
		exitOn(err)
		fmt.Printf("Loggade ut %d inloggningar för %s.\n", n, u.Email)
	case "delete":
		exitOn(st.DeleteUser(ctx, u.ID))
		fmt.Printf("Tog bort %s.\n", u.Email)
	}
}

// askPassword reads a new password twice. On a terminal nothing is shown; otherwise (e.g.
// piped) it reads one line and uses it for both.
func askPassword() (string, error) {
	var pw string
	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprintf(os.Stderr, "Nytt lösenord (minst %d tecken): ", auth.MinPasswordLen)
		b1, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", err
		}
		fmt.Fprint(os.Stderr, "Upprepa lösenordet: ")
		b2, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", err
		}
		if string(b1) != string(b2) {
			return "", errors.New("lösenorden matchar inte")
		}
		pw = string(b1)
	} else {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && line == "" {
			return "", errors.New("inget lösenord på stdin")
		}
		pw = strings.TrimRight(line, "\r\n")
	}
	return auth.HashPassword(pw)
}

func list(ctx context.Context, st *store.Store) error {
	users, err := st.ListUsers(ctx)
	if err != nil {
		return err
	}
	if len(users) == 0 {
		fmt.Println("Inga användare än. Skapa en med: npm run user -- create -email <e-post>")
		return nil
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tE-POST\tNAMN\tSTATUS\tSENAST INLOGGAD")
	for _, u := range users {
		status, last := "aktiv", "–"
		if u.Disabled {
			status = "spärrad"
		}
		if u.LastLoginAt != nil {
			last = u.LastLoginAt.Local().Format("2006-01-02 15:04")
		}
		fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\n", u.ID, u.Email, u.Name, status, last)
	}
	return w.Flush()
}

func usage() {
	fmt.Fprintln(os.Stderr, `Användning:
  user create  -email <e-post> [-name <namn>]   skapa användare (frågar efter lösenord)
  user list                                      lista användare
  user passwd  -email <e-post>                   byt lösenord (loggar ut överallt)
  user disable -email <e-post>                   spärra (loggar ut överallt)
  user enable  -email <e-post>                   häv spärr
  user logout  -email <e-post>                   logga ut alla inloggningar
  user delete  -email <e-post>                   ta bort användaren`)
	os.Exit(2)
}

func exitOn(err error) {
	if err != nil {
		exit(err)
	}
}

func exit(err error) {
	fmt.Fprintln(os.Stderr, "fel:", err)
	os.Exit(1)
}

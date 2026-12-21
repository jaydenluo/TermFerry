package team

import (
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	"termferry/internal/service"
	"termferry/internal/store"
	"termferry/internal/team"
)

func RunCommand(args []string) bool {
	if len(args) == 0 {
		return false
	}
	var err error
	switch args[0] {
	case "--team-init":
		flags := flag.NewFlagSet(args[0], flag.ExitOnError)
		db := flags.String("db", "", "dedicated team database path")
		owner := flags.String("owner", "", "administrator's public identity from TermFerry Settings")
		_ = flags.Parse(args[1:])
		if flags.NArg() != 0 || *db == "" || !team.ValidIdentity(*owner) {
			err = errors.New("usage: TermFerry --team-init --db PATH --owner PUBLIC_ID")
		} else {
			err = store.InitTeamStore(*db, *owner)
		}
	case "--team-serve":
		flags := flag.NewFlagSet(args[0], flag.ExitOnError)
		db := flags.String("db", "", "dedicated team database path")
		listen := flags.String("listen", "127.0.0.1:8443", "HTTPS listen address")
		cert := flags.String("cert", "", "TLS certificate chain in PEM format")
		key := flags.String("key", "", "TLS private key in PEM format")
		_ = flags.Parse(args[1:])
		if flags.NArg() != 0 || *db == "" || *cert == "" || *key == "" || *listen == "" {
			err = errors.New("usage: TermFerry --team-serve --db PATH --listen ADDRESS --cert PEM --key PEM")
		} else {
			err = serveTeam(*db, *listen, *cert, *key)
		}
	default:
		return false
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	return true
}

func serveTeam(path, address, cert, key string) error {
	db, err := store.OpenTeamStore(path)
	if err != nil {
		return err
	}
	defer db.Close()
	server := &http.Server{
		Addr: address, Handler: team.NewServer(db, service.SanitizeTeamText),
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second,
		MaxHeaderBytes: 16 << 10,
	}
	return server.ListenAndServeTLS(cert, key)
}

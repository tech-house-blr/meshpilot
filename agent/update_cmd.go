//go:build linux || windows

package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
)

func updateCommand(args []string) {
	fs := flag.NewFlagSet("update", flag.ExitOnError)
	state := fs.String("state", defaultStateDir(), "folder holding the agent's identity")
	base := fs.String("base", releaseBase, "where to download the release from (it must still be signed)")
	fs.Parse(args)
	exe, err := os.Executable()
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(*state, 0o700); err != nil {
		log.Fatal(err)
	}
	lock, err := os.OpenFile(filepath.Join(*state, "update.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		log.Fatal(err)
	}
	if lockFile(lock) != nil {
		log.Fatal("another update is running")
	}
	st := runUpdate(*base, releaseKey, version, exe, *state, newService(*state))
	fmt.Println(strings.TrimSpace("update: " + st.State + " " + st.Message))
	if st.State == "failed" || st.State == "rolled_back" {
		os.Exit(1)
	}
}

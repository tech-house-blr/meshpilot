// meshpilot-agent shares this machine's screen with a Mesh Pilot server over RFB.
package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strings"
	"time"
)

func serveConn(conn net.Conn, load func() (*Identity, error), replay *Replay, c Capturer, i Injector, name, state string) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	// A connection that closes without sending anything is the server checking that the agent is up. It asks for
	// nothing, so it is not logged as a failed login.
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := r.Peek(1); err == io.EOF {
		return
	}
	claims, err := checkPreamble(r, conn, load, replay, 5*time.Second, func(t time.Time) { conn.SetDeadline(t) })
	if err != nil {
		log.Printf("%s: rejected: %v", conn.RemoteAddr(), err)
		return
	}
	if claims.Aud != "screen" {
		if claims.Aud == "update" {
			log.Printf("%s: update requested by %s (grant %s)", conn.RemoteAddr(), claims.Sub, claims.JTI)
		}
		serveControl(conn, claims.Aud, state)
		return
	}
	log.Printf("%s: connected for %s (grant %s)", conn.RemoteAddr(), claims.Sub, claims.JTI)
	err = newSession(conn, r, c, i, name).serve()
	log.Printf("%s: closed: %v", conn.RemoteAddr(), err)
}

func enrolCommand(args []string) {
	fs := flag.NewFlagSet("enrol", flag.ExitOnError)
	server := fs.String("server", "", "Mesh Pilot server, for example https://atlas.example.ts.net:8443")
	code := fs.String("code", "", "one-time enrolment code from the Machines page")
	host, _ := os.Hostname()
	name := fs.String("name", strings.TrimSpace(host), "name to show for this machine")
	addr := fs.String("addr", "", "address the server will reach this agent on, such as 100.64.0.5:5901 (default: this machine's Tailscale address)")
	state := fs.String("state", defaultStateDir(), "folder for the agent's identity")
	fs.Parse(args)
	if *server == "" || *code == "" {
		log.Fatal("usage: meshpilot-agent enrol --server URL --code CODE [--name NAME] [--addr HOST:PORT]")
	}
	own, err := ownAddress(*addr)
	if err != nil {
		log.Fatal(err)
	}
	id, err := enrol(*server, *code, *name, own, *state, nil)
	if err != nil {
		log.Fatalf("enrolment failed: %v", err)
	}
	fmt.Printf("Enrolled as %s.\nThe server's key fingerprint is %s. Check it matches the one shown on the Machines page.\nIdentity saved to %s\n",
		id.Device, fingerprint(id.serverKey()), identityPath(*state))
}

func unenrolCommand(args []string) {
	fs := flag.NewFlagSet("unenrol", flag.ExitOnError)
	state := fs.String("state", defaultStateDir(), "folder holding the agent's identity")
	fs.Parse(args)
	if err := os.Remove(identityPath(*state)); err != nil {
		log.Fatalf("nothing to remove: %v", err)
	}
	fmt.Println("Identity removed. This agent now refuses every connection until it is enrolled again.")
}

// version is set at build time (-ldflags "-X main.version=...") for releases.
var version = "dev"

func main() {
	if len(os.Args) > 1 {
		if platformCommand(os.Args[1], os.Args[2:]) {
			return
		}
		switch os.Args[1] {
		case "install-service":
			installServiceCommand(os.Args[2:])
			return
		case "uninstall":
			uninstallCommand(os.Args[2:])
			return
		case "version", "--version", "-version":
			fmt.Println("meshpilot-agent", version)
			return
		case "enrol":
			enrolCommand(os.Args[2:])
			return
		case "update":
			updateCommand(os.Args[2:])
			return
		case "unenrol":
			unenrolCommand(os.Args[2:])
			return
		}
	}
	listen := flag.String("listen", "127.0.0.1:5901", "address to listen on (use the Tailscale address in production)")
	state := flag.String("state", defaultStateDir(), "folder holding the agent's identity (see: meshpilot-agent enrol)")
	demo := flag.Bool("demo", false, "serve a synthetic screen and log input instead of using the real desktop")
	backend := flag.String("backend", "auto", "screen backend: auto, x11, wayland or kde on Linux, windows on Windows")
	display := flag.String("display", "", "X display or Wayland socket to use instead of $DISPLAY / $WAYLAND_DISPLAY")
	flag.Parse()
	if _, err := loadIdentity(*state); err != nil {
		log.Fatalf("this agent is not enrolled (%v). Run: meshpilot-agent enrol --server URL --code CODE", err)
	}
	var cap Capturer = &testScreen{W: 640, H: 360}
	var in Injector = &logInput{}
	if !*demo {
		var err error
		cap, in, err = openScreen(*backend, *display)
		if err != nil {
			log.Printf("cannot open the screen: %v", err)
			if errors.Is(err, errUnsupported) {
				os.Exit(exitUnsupported)
			}
			os.Exit(1)
		}
		screenKind, screenNote = screenMode(cap)
		if screenNote != "" {
			log.Printf("screen: sending screenshots, not live video: %s", screenNote)
		}
	}
	host, _ := os.Hostname()
	name := "Mesh Pilot agent on " + strings.TrimSpace(host)
	load := func() (*Identity, error) { return loadIdentity(*state) }
	replay := NewReplay()
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("listening on %s", ln.Addr())
	if err := markReady(*state); err != nil {
		log.Printf("could not record that the agent is ready: %v", err)
	}
	for {
		conn, err := ln.Accept()
		if err != nil {
			log.Fatal(err)
		}
		go serveConn(conn, load, replay, cap, in, name, *state)
	}
}

type logInput struct{}

func (logInput) Pointer(x, y int, b uint8) { log.Printf("pointer %d,%d buttons=%d", x, y, b) }
func (logInput) Key(k uint32, down bool)   { log.Printf("key %#x down=%v", k, down) }
func (logInput) Clipboard(t string)        { log.Printf("clipboard %d bytes", len(t)) }

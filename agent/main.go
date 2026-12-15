// meshpilot-agent shares this machine's screen with a Mesh Pilot server over RFB.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"strings"
	"time"
)

func serveConn(conn net.Conn, tokenHash string, c Capturer, i Injector, name string) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	if err := checkPreamble(r, conn, tokenHash, 5*time.Second, func(t time.Time) { conn.SetDeadline(t) }); err != nil {
		log.Printf("%s: rejected: %v", conn.RemoteAddr(), err)
		return
	}
	log.Printf("%s: connected", conn.RemoteAddr())
	err := newSession(conn, r, c, i, name).serve()
	log.Printf("%s: closed: %v", conn.RemoteAddr(), err)
}

func enrolCommand(args []string) {
	fs := flag.NewFlagSet("enrol", flag.ExitOnError)
	server := fs.String("server", "", "Mesh Pilot server, for example https://atlas.example.ts.net:8443")
	code := fs.String("code", "", "one-time enrolment code from the Machines page")
	host, _ := os.Hostname()
	name := fs.String("name", strings.TrimSpace(host), "name to show for this machine")
	addr := fs.String("addr", "", "address the server will reach this agent on, such as 100.64.0.5:5901")
	state := fs.String("state", defaultStateDir(), "folder for the agent's identity")
	fs.Parse(args)
	if *server == "" || *code == "" {
		log.Fatal("usage: meshpilot-agent enrol --server URL --code CODE [--name NAME] [--addr HOST:PORT]")
	}
	id, err := enrol(*server, *code, *name, *addr, *state, nil)
	if err != nil {
		log.Fatalf("enrolment failed: %v", err)
	}
	fmt.Printf("Enrolled as %s.\nThe server's key fingerprint is %s. Check it matches the one shown on the Machines page.\nIdentity saved to %s\n",
		id.Device, fingerprint(id.serverKey()), identityPath(*state))
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "enrol" {
		enrolCommand(os.Args[2:])
		return
	}
	listen := flag.String("listen", "127.0.0.1:5901", "address to listen on (use the Tailscale address in production)")
	hash := flag.String("token-hash", os.Getenv("MESHPILOT_AGENT_TOKEN_HASH"), "SHA-256 hex of the access token")
	demo := flag.Bool("demo", false, "serve a synthetic screen and log input instead of using the real desktop")
	flag.Parse()
	if len(*hash) != 64 {
		log.Fatal("a 64-character --token-hash (or MESHPILOT_AGENT_TOKEN_HASH) is required")
	}
	if !*demo {
		log.Fatal("no screen backend for this platform yet; use --demo")
	}
	host, _ := os.Hostname()
	name := "Mesh Pilot agent on " + strings.TrimSpace(host)
	var in Injector = &logInput{}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("listening on %s", ln.Addr())
	for {
		conn, err := ln.Accept()
		if err != nil {
			log.Fatal(err)
		}
		go serveConn(conn, strings.ToLower(*hash), &testScreen{W: 640, H: 360}, in, name)
	}
}

type logInput struct{}

func (logInput) Pointer(x, y int, b uint8) { log.Printf("pointer %d,%d buttons=%d", x, y, b) }
func (logInput) Key(k uint32, down bool)   { log.Printf("key %#x down=%v", k, down) }
func (logInput) Clipboard(t string)        { log.Printf("clipboard %d bytes", len(t)) }

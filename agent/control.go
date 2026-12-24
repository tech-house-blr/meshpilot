package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
)

// A control connection starts with "MPAGENTC <grant>\n" instead of the screen's preamble. The grant says what it
// is for: "info" asks for the version and the last update's outcome, "update" starts a self-update. The server
// cannot say what to install; that is decided by the release signature.
const controlPreamble = "MPAGENTC "

type controlReply struct {
	Version   string        `json:"version"`
	Updatable bool          `json:"updatable"`
	Update    *updateStatus `json:"update,omitempty"`
	Screen    string        `json:"screen,omitempty"`      // "live" or "screenshots"
	Note      string        `json:"screen_note,omitempty"` // why it is not live
	Wifi      string        `json:"wifi_warning,omitempty"`
	Error     string        `json:"error,omitempty"`
}

var beginUpdate = startUpdate

// screenKind and screenNote describe the open screen (see screenMode). They are set once, before listening.
var screenKind, screenNote string

func serveControl(w io.Writer, aud, state string) {
	r := controlReply{Version: version, Updatable: canSelfUpdate(), Update: readStatus(state), Screen: screenKind, Note: screenNote, Wifi: wifiWarning()}
	if aud == "update" {
		if err := beginUpdate(state); err != nil {
			r.Error = err.Error()
		}
	}
	json.NewEncoder(w).Encode(r) // one line
}

func readyPath(state string) string { return filepath.Join(state, "ready") }

// markReady records that this version has opened the screen and is listening. The updater waits for it.
func markReady(state string) error {
	return os.WriteFile(readyPath(state), []byte(version+" "+strconv.Itoa(os.Getpid())+"\n"), 0o600)
}

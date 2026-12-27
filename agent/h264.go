package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"time"
)

const (
	encH264 = 50 // the RFB "Open H.264" encoding; the browser decodes it with WebCodecs

	h264FirstWait = 3 * time.Second // how long one frame may take to come back from the encoder
	maxFLVTag     = 32 << 20
)

// frameEncoder turns screen frames into H.264. Each call returns one access unit in Annex B form (with SPS and
// PPS in front of every keyframe), which is what the browser's decoder takes.
type frameEncoder interface {
	Encode(rgba []byte) ([]byte, error)
	Close()
}

// h264Usable says whether this machine can encode H.264 at all. It is a variable so tests can replace it.
var h264Usable = func() bool { return h264Kind() != "" }

// newH264 starts an encoder for frames of the given size. It is a variable so tests can replace it.
var newH264 = func(w, h int) (frameEncoder, error) { return startFFmpeg(kindForSize(h264Kind(), w, h), w, h) }

var (
	kindOnce sync.Once
	kindVal  string
)

// encoderKinds lists the encoders to try on a system, best first: the graphics hardware, then the CPU.
func encoderKinds(goos string) []string {
	if goos == "windows" {
		return []string{"nvenc", "qsv", "amf", "x264"} // NVIDIA, Intel, AMD
	}
	return []string{"vaapi", "x264"}
}

// pickEncoder returns the first encoder that works, or "".
func pickEncoder(kinds []string, probe func(string) error) string {
	for _, k := range kinds {
		if probe(k) == nil {
			return k
		}
	}
	return ""
}

// h264Kind picks the encoder once per process, or "" when ffmpeg is missing or none works. MESHPILOT_H264=off turns
// the whole thing off.
func h264Kind() string {
	kindOnce.Do(func() {
		if os.Getenv("MESHPILOT_H264") == "off" {
			return
		}
		if ffmpegPath() == "" {
			return
		}
		kindVal = pickEncoder(encoderKinds(runtime.GOOS), func(k string) error {
			if k == "vaapi" {
				if _, err := os.Stat("/dev/dri/renderD128"); err != nil {
					return err
				}
			}
			return probeFFmpeg(k)
		})
	})
	return kindVal
}

// Hardware H.264 encoders stop at 4096 pixels a side; wider desktops (two monitors) go to the CPU.
const hwMaxSide = 4096

func kindForSize(kind string, w, h int) string {
	if kind != "" && (w > hwMaxSide || h > hwMaxSide) {
		return "x264"
	}
	return kind
}

const probeSize = 256 // hardware encoders refuse very small pictures

// probeFFmpeg encodes a few blank frames to see that the encoder really works here.
func probeFFmpeg(kind string) error {
	e, err := startFFmpeg(kind, probeSize, probeSize)
	if err != nil {
		return err
	}
	defer e.Close()
	px := make([]byte, probeSize*probeSize*4)
	for i := 0; i < 2; i++ {
		if _, err := e.Encode(px); err != nil {
			return err
		}
	}
	return nil
}

func ffmpegArgs(kind string, w, h int) []string {
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin"}
	if kind == "vaapi" {
		args = append(args, "-vaapi_device", "/dev/dri/renderD128")
	}
	args = append(args, "-f", "rawvideo", "-pix_fmt", "rgba", "-s", fmt.Sprintf("%dx%d", w, h),
		"-use_wallclock_as_timestamps", "1", "-i", "-")
	crop := "crop=trunc(iw/2)*2:trunc(ih/2)*2"
	// The CPU and the Windows hardware encoders take the same converted pictures.
	planar := func(format string) string {
		return crop + ",scale=out_color_matrix=bt709:out_range=tv,format=" + format
	}
	switch kind {
	case "vaapi":
		args = append(args, "-vf", crop+",format=bgra,hwupload,scale_vaapi=format=nv12:out_color_matrix=bt709:out_range=tv",
			"-c:v", "h264_vaapi", "-qp", "22", "-async_depth", "1", "-bf", "0")
	case "nvenc":
		args = append(args, "-vf", planar("yuv420p"), "-c:v", "h264_nvenc", "-preset", "p1", "-tune", "ull",
			"-zerolatency", "1", "-delay", "0", "-rc", "vbr", "-cq", "23", "-b:v", "0", "-bf", "0")
	case "qsv":
		args = append(args, "-vf", planar("nv12"), "-c:v", "h264_qsv", "-preset", "veryfast", "-async_depth", "1",
			"-global_quality", "23", "-bf", "0")
	case "amf":
		args = append(args, "-vf", planar("nv12"), "-c:v", "h264_amf", "-usage", "ultralowlatency", "-quality", "speed",
			"-rc", "cqp", "-qp_i", "22", "-qp_p", "22", "-bf", "0")
	default:
		args = append(args, "-vf", planar("yuv420p"),
			"-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-crf", "21", "-threads", "1",
			"-x264-params", "slices=1:sliced-threads=0:keyint=infinite:repeat-headers=1")
	}
	// One slice per frame, no timestamps stretched to a fixed rate, headers on every keyframe, every packet written at once.
	// FLV only wraps the stream: it gives each picture's length, so a picture is known to be whole the moment it arrives.
	return append(args, "-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709", "-color_range", "tv",
		"-g", "600", "-fps_mode", "passthrough", "-bsf:v", "dump_extra=freq=keyframe",
		"-flush_packets", "1", "-avioflags", "direct", "-flvflags", "no_duration_filesize", "-f", "flv", "-")
}

type ffmpegEnc struct {
	cmd      *exec.Cmd
	in       io.WriteCloser
	pictures chan []byte
	w, h     int
}

func startFFmpeg(kind string, w, h int) (*ffmpegEnc, error) {
	if kind == "" {
		return nil, errors.New("no H.264 encoder available")
	}
	cmd := exec.Command(ffmpegPath(), ffmpegArgs(kind, w, h)...)
	hideWindow(cmd)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	e := &ffmpegEnc{cmd: cmd, in: in, pictures: make(chan []byte, 4), w: w, h: h}
	go func() {
		defer close(e.pictures)
		readFLV(out, func(p []byte) { e.pictures <- p })
		io.Copy(io.Discard, out) // never leave ffmpeg blocked on a full pipe
	}()
	return e, nil
}

// Encode feeds one frame and returns the picture the encoder makes from it.
func (e *ffmpegEnc) Encode(rgba []byte) ([]byte, error) {
	if len(rgba) != e.w*e.h*4 {
		return nil, errors.New("frame size changed")
	}
	if _, err := e.in.Write(rgba); err != nil {
		return nil, err
	}
	deadline := time.NewTimer(h264FirstWait)
	defer deadline.Stop()
	select {
	case p, ok := <-e.pictures:
		if !ok {
			return nil, errors.New("encoder stopped")
		}
		return p, nil
	case <-deadline.C:
		return nil, errors.New("encoder gave no picture")
	}
}

// readFLV takes the H.264 pictures out of an FLV stream and passes each on in Annex B form, until the stream ends
// or stops making sense.
func readFLV(r io.Reader, picture func([]byte)) {
	head := make([]byte, 13) // file header and the first "previous tag size"
	if _, err := io.ReadFull(r, head); err != nil || string(head[:3]) != "FLV" {
		return
	}
	for {
		if _, err := io.ReadFull(r, head[:11]); err != nil {
			return
		}
		n := int(head[1])<<16 | int(head[2])<<8 | int(head[3])
		if n > maxFLVTag {
			return
		}
		tag := make([]byte, n+4) // the data, then this tag's size
		if _, err := io.ReadFull(r, tag); err != nil {
			return
		}
		// A video tag holding coded pictures: codec byte, packet type 1, three bytes of time, then the NAL units.
		if head[0] == 9 && n > 5 && tag[0]&0x0f == 7 && tag[1] == 1 {
			if p := annexB(tag[5:n]); hasSlice(p) {
				picture(p)
			}
		}
	}
}

// annexB rewrites NAL units that carry a 4-byte length into ones that start with a start code, in place.
func annexB(b []byte) []byte {
	for i := 0; i+4 <= len(b); {
		n := int(binary.BigEndian.Uint32(b[i:]))
		if n < 0 || n > len(b)-i-4 {
			return nil
		}
		binary.BigEndian.PutUint32(b[i:], 1)
		i += 4 + n
	}
	return b
}

func (e *ffmpegEnc) Close() {
	e.in.Close()
	if e.cmd.Process != nil {
		e.cmd.Process.Kill()
	}
	go e.cmd.Wait()
}

// hasSlice reports whether b holds the start of a coded picture (an H.264 slice NAL unit, type 1 or 5).
func hasSlice(b []byte) bool {
	for i := 0; i+3 < len(b); {
		j := bytes.Index(b[i:], []byte{0, 0, 1})
		if j < 0 {
			return false
		}
		i += j + 3
		if i >= len(b) {
			return false
		}
		if t := b[i] & 0x1f; t == 1 || t == 5 {
			return true
		}
	}
	return false
}

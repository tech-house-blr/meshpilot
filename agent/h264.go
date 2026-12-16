package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"
)

const (
	encH264 = 50 // the RFB "Open H.264" encoding; the browser decodes it with WebCodecs

	h264FirstWait = 3 * time.Second       // how long one frame may take to come back from the encoder
	h264Settle    = 10 * time.Millisecond // a packet is whole once the encoder has said nothing for this long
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
var newH264 = func(w, h int) (frameEncoder, error) { return startFFmpeg(h264Kind(), w, h) }

var (
	kindOnce sync.Once
	kindVal  string
)

// h264Kind picks the encoder once per process: "vaapi" (the GPU), "x264" (the CPU), or "" when ffmpeg is missing or
// neither works. MESHPILOT_H264=off turns the whole thing off.
func h264Kind() string {
	kindOnce.Do(func() {
		if os.Getenv("MESHPILOT_H264") == "off" {
			return
		}
		if _, err := exec.LookPath("ffmpeg"); err != nil {
			return
		}
		for _, k := range []string{"vaapi", "x264"} {
			if k == "vaapi" {
				if _, err := os.Stat("/dev/dri/renderD128"); err != nil {
					continue
				}
			}
			if probeFFmpeg(k) == nil {
				kindVal = k
				return
			}
		}
	})
	return kindVal
}

// probeFFmpeg encodes a few blank frames to see that the encoder really works here.
func probeFFmpeg(kind string) error {
	e, err := startFFmpeg(kind, 64, 64)
	if err != nil {
		return err
	}
	defer e.Close()
	px := make([]byte, 64*64*4)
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
	if kind == "vaapi" {
		args = append(args, "-vf", crop+",format=bgra,hwupload,scale_vaapi=format=nv12:out_color_matrix=bt709:out_range=tv",
			"-c:v", "h264_vaapi", "-qp", "22", "-async_depth", "1", "-bf", "0")
	} else {
		args = append(args, "-vf", crop+",scale=out_color_matrix=bt709:out_range=tv,format=yuv420p",
			"-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-crf", "21", "-threads", "1",
			"-x264-params", "slices=1:sliced-threads=0:keyint=infinite:repeat-headers=1")
	}
	// One slice per frame, no timestamps stretched to a fixed rate, headers on every keyframe, every packet written at once.
	return append(args, "-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709", "-color_range", "tv",
		"-g", "600", "-fps_mode", "passthrough", "-bsf:v", "dump_extra=freq=keyframe",
		"-flush_packets", "1", "-avioflags", "direct", "-f", "h264", "-")
}

type ffmpegEnc struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	chunks chan []byte
	w, h   int
}

func startFFmpeg(kind string, w, h int) (*ffmpegEnc, error) {
	if kind == "" {
		return nil, errors.New("no H.264 encoder available")
	}
	cmd := exec.Command("ffmpeg", ffmpegArgs(kind, w, h)...)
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
	e := &ffmpegEnc{cmd: cmd, in: in, chunks: make(chan []byte, 64), w: w, h: h}
	go func() {
		defer close(e.chunks)
		for {
			b := make([]byte, 64<<10)
			n, err := out.Read(b)
			if n > 0 {
				e.chunks <- b[:n]
			}
			if err != nil {
				return
			}
		}
	}()
	return e, nil
}

// Encode feeds one frame and returns the packet the encoder makes from it.
func (e *ffmpegEnc) Encode(rgba []byte) ([]byte, error) {
	if len(rgba) != e.w*e.h*4 {
		return nil, errors.New("frame size changed")
	}
	if _, err := e.in.Write(rgba); err != nil {
		return nil, err
	}
	var buf []byte
	deadline := time.NewTimer(h264FirstWait)
	defer deadline.Stop()
	for {
		wait := h264Settle
		if !hasSlice(buf) {
			wait = h264FirstWait
		}
		select {
		case c, ok := <-e.chunks:
			if !ok {
				return nil, errors.New("encoder stopped")
			}
			buf = append(buf, c...)
		case <-time.After(wait):
			if hasSlice(buf) {
				return buf, nil
			}
			return nil, errors.New("encoder gave no picture")
		case <-deadline.C:
			return nil, errors.New("encoder too slow")
		}
	}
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

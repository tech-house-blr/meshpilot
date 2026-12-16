# Runs GStreamer on a PipeWire screen-cast node and writes H.264 to stdout as [4-byte length][Annex B access unit].
# Started by the agent: cast_helper.py NODE. It exits when its stdin closes (the agent went away) or on a fatal error.
import os, struct, sys, threading
import gi
gi.require_version("Gst", "1.0")
from gi.repository import Gst, GLib

Gst.init(None)
node = sys.argv[1]
out = sys.stdout.buffer

CHAINS = {
    "va": ("vah264enc", "vapostproc ! video/x-raw(memory:VAMemory),format=NV12 ! vah264enc rate-control=cqp qpi=24 qpp=24 key-int-max=600"),
    "x264": ("x264enc", "videoconvert ! video/x-raw,format=NV12 ! x264enc tune=zerolatency speed-preset=ultrafast bitrate=8000 key-int-max=600"),
}


def watch_stdin():
    try:
        sys.stdin.buffer.read()
    finally:
        os._exit(0)


threading.Thread(target=watch_stdin, daemon=True).start()


def attempt(name):
    """Start one encoder chain. Returns True once pictures flow, False if it failed to start."""
    factory, chain = CHAINS[name]
    if Gst.ElementFactory.find(factory) is None:
        return False
    desc = ("pipewiresrc path=%s do-timestamp=true ! queue max-size-buffers=2 leaky=downstream ! %s ! "
            "h264parse config-interval=-1 ! video/x-h264,stream-format=byte-stream,alignment=au ! "
            "appsink name=s emit-signals=true sync=false max-buffers=8 drop=false") % (node, chain)
    try:
        pipe = Gst.parse_launch(desc)
    except GLib.Error as e:
        sys.stderr.write("%s: %s\n" % (name, e))
        return False
    sink = pipe.get_by_name("s")
    state = {"first": False}

    def on_sample(s):
        buf = s.emit("pull-sample").get_buffer()
        data = buf.extract_dup(0, buf.get_size())
        state["first"] = True
        out.write(struct.pack(">I", len(data)))
        out.write(data)  # blocks while the agent is behind; the leaky queue in front of the encoder drops raw frames then
        out.flush()
        return Gst.FlowReturn.OK

    sink.connect("new-sample", on_sample)
    bus = pipe.get_bus()
    pipe.set_state(Gst.State.PLAYING)
    loop = GLib.MainLoop()
    result = {"ok": False}
    ticks = {"n": 0}

    def poll():
        ticks["n"] += 1
        m = bus.pop_filtered(Gst.MessageType.ERROR | Gst.MessageType.EOS)
        if m is not None:
            if m.type == Gst.MessageType.ERROR:
                sys.stderr.write("%s: %s\n" % (name, m.parse_error()[0].message))
            if state["first"]:
                os._exit(1)  # it was working and then stopped: let the agent decide
            loop.quit()
            return False
        if not state["first"] and ticks["n"] > 25:  # five seconds with no picture
            sys.stderr.write("%s: no picture after 5 s\n" % name)
            loop.quit()
            return False
        if state["first"]:
            result["ok"] = True
            loop.quit()
            return False
        return True

    GLib.timeout_add(200, poll)
    loop.run()
    if result["ok"]:
        return pipe
    pipe.set_state(Gst.State.NULL)
    return False


order = [os.environ["MESHPILOT_H264_ENC"]] if os.environ.get("MESHPILOT_H264_ENC") in CHAINS else ["va", "x264"]
pipe = None
for name in order:
    pipe = attempt(name)
    if pipe:
        sys.stderr.write("encoder: %s\n" % name)
        break
if not pipe:
    sys.exit(2)


def watch_bus():
    bus = pipe.get_bus()
    while True:
        m = bus.timed_pop_filtered(Gst.CLOCK_TIME_NONE, Gst.MessageType.ERROR | Gst.MessageType.EOS)
        if m is not None:
            if m.type == Gst.MessageType.ERROR:
                sys.stderr.write("%s\n" % m.parse_error()[0].message)
            os._exit(1)


threading.Thread(target=watch_bus, daemon=True).start()
GLib.MainLoop().run()

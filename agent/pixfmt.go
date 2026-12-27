package main

// bgrxToRGBA converts B,G,R,X bytes into R,G,B,A (alpha forced opaque). X11 and Windows both capture in this order.
func bgrxToRGBA(in []byte) []byte {
	out := make([]byte, len(in))
	for i := 0; i+3 < len(in); i += 4 {
		out[i], out[i+1], out[i+2], out[i+3] = in[i+2], in[i+1], in[i], 255
	}
	return out
}

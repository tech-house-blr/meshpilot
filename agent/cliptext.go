package main

import "unicode/utf16"

// windowsClipboardText converts RFB cut text, which the browser sends as Latin-1, into what the Windows clipboard
// holds: NUL-terminated UTF-16 with CR LF line ends.
func windowsClipboardText(text string) []uint16 {
	if len(text) > maxClipboard {
		text = text[:maxClipboard]
	}
	out := make([]rune, 0, len(text)+1)
	for i := 0; i < len(text); i++ {
		switch c := text[i]; c {
		case 0: // would end the string early
		case '\r':
		case '\n':
			out = append(out, '\r', '\n')
		default:
			out = append(out, rune(c))
		}
	}
	return utf16.Encode(append(out, 0))
}

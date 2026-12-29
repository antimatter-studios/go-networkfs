package main

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// sanitizeDisplay makes an attacker-controlled string safe to print to a
// terminal without changing ordinary printable names.
//
// Remote file names can contain any byte the server permits, including ESC,
// CSI/OSC introducers, C0/C1 controls, DEL, CR/LF and invalid UTF-8. Any of
// those would otherwise reach the terminal and be interpreted as a control
// sequence rather than text. Each is rendered as a visible escape (\x1b, \n,
// \r, \t, \xNN) so the rendered output contains no raw control characters and
// names that differ only in control bytes stay distinguishable.
//
// Only for display: paths used to talk to the driver stay unsanitized.
func sanitizeDisplay(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			fmt.Fprintf(&b, `\x%02x`, s[i])
			i++
			continue
		}
		switch {
		case r == '\x1b':
			b.WriteString(`\x1b`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == 0x7f:
			b.WriteString(`\x7f`)
		case r < 0x20 || (r >= 0x80 && r <= 0x9f):
			fmt.Fprintf(&b, `\x%02x`, r)
		default:
			b.WriteRune(r)
		}
		i += size
	}
	return b.String()
}

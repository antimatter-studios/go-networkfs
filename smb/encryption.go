package smb

import (
	"encoding/binary"
	"fmt"
	"net"
	"strings"
	"sync/atomic"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

type encryptionMode int

const (
	encryptionOff encryptionMode = iota
	encryptionRequired
)

// encryptionFrom reads the optional smb_encrypt config key. Encryption is
// opt-in because this is a client: existing SMB2 and plaintext servers must
// keep working. "required" makes the mount fail closed unless encrypted
// traffic is actually negotiated.
func encryptionFrom(config map[string]string) (encryptionMode, error) {
	raw := strings.TrimSpace(config["smb_encrypt"])
	switch raw {
	case "", "off":
		return encryptionOff, nil
	case "required":
		return encryptionRequired, nil
	default:
		return encryptionOff, &api.DriverError{
			Code:    10,
			Message: fmt.Sprintf("config smb_encrypt must be \"off\" or \"required\", got %q", raw),
		}
	}
}

var smb3EncryptedFrameMagic = [4]byte{0xFD, 'S', 'M', 'B'}

// encryptionFrameScanner follows the Direct TCP 4-byte length framing in one
// direction and notes whether any payload starts with the SMB3 encrypted
// transform protocol id. It does not buffer payloads.
type encryptionFrameScanner struct {
	hdr       [4]byte
	hdrLen    int
	remaining int
	prefix    [4]byte
	prefixLen int
	encrypted atomic.Bool
}

func (s *encryptionFrameScanner) feed(p []byte) {
	for len(p) > 0 {
		if s.remaining == 0 {
			n := copy(s.hdr[s.hdrLen:], p)
			s.hdrLen += n
			p = p[n:]
			if s.hdrLen < len(s.hdr) {
				continue
			}
			s.remaining = int(binary.BigEndian.Uint32(s.hdr[:]))
			s.hdrLen = 0
			s.prefixLen = 0
			continue
		}
		n := len(p)
		if n > s.remaining {
			n = s.remaining
		}
		if s.prefixLen < len(s.prefix) {
			k := len(s.prefix) - s.prefixLen
			if k > n {
				k = n
			}
			copy(s.prefix[s.prefixLen:], p[:k])
			s.prefixLen += k
			if s.prefixLen == len(s.prefix) && s.prefix == smb3EncryptedFrameMagic {
				s.encrypted.Store(true)
			}
		}
		s.remaining -= n
		p = p[n:]
	}
}

// encryptionObserver wraps the socket given to go-smb2 and records whether
// SMB3 encrypted transform frames crossed it in both directions.
type encryptionObserver struct {
	net.Conn
	inbound  encryptionFrameScanner
	outbound encryptionFrameScanner
}

func (o *encryptionObserver) Read(p []byte) (int, error) {
	n, err := o.Conn.Read(p)
	if n > 0 {
		o.inbound.feed(p[:n])
	}
	return n, err
}

func (o *encryptionObserver) Write(p []byte) (int, error) {
	n, err := o.Conn.Write(p)
	if n > 0 {
		o.outbound.feed(p[:n])
	}
	return n, err
}

func (o *encryptionObserver) encrypted() bool {
	return o.inbound.encrypted.Load() && o.outbound.encrypted.Load()
}

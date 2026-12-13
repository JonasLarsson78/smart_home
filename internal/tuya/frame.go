package tuya

import (
	"bufio"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
)

// Wire format, see TinyTuya (github.com/jasonacox/tinytuya) for the reference implementation.
//
//	55AA (3.1–3.4): prefix seq cmd len | [retcode] payload | crc32 or hmac-sha256 | suffix
//	6699 (3.5):     prefix 0x0000 seq cmd len | iv(12) ciphertext tag(16) | suffix
const (
	prefix55AA uint32 = 0x000055AA
	suffix55AA uint32 = 0x0000AA55
	prefix6699 uint32 = 0x00006699
	suffix6699 uint32 = 0x00009966

	maxFrameLen = 64 << 10
)

// Command codes.
const (
	cmdSessKeyNegStart  uint32 = 0x03
	cmdSessKeyNegResp   uint32 = 0x04
	cmdSessKeyNegFinish uint32 = 0x05
	cmdControl          uint32 = 0x07
	cmdStatus           uint32 = 0x08
	cmdHeartBeat        uint32 = 0x09
	cmdDPQuery          uint32 = 0x0a
	cmdControlNew       uint32 = 0x0d
	cmdDPQueryNew       uint32 = 0x10
	cmdUpdateDPS        uint32 = 0x12
)

// Commands that are sent without the "3.x" + 12 zero bytes version header.
var noVersionHeader = map[uint32]bool{
	cmdDPQuery: true, cmdDPQueryNew: true, cmdUpdateDPS: true, cmdHeartBeat: true,
	cmdSessKeyNegStart: true, cmdSessKeyNegResp: true, cmdSessKeyNegFinish: true,
}

func versionHeader(version string) []byte {
	return append([]byte(version), make([]byte, 12)...)
}

type frame struct {
	prefix   uint32
	seq, cmd uint32
	header   []byte // raw header bytes (needed for checksums / GCM AAD)
	body     []byte // everything between header and suffix
}

func readFrame(r *bufio.Reader) (frame, error) {
	var f frame
	start := make([]byte, 4)
	if _, err := io.ReadFull(r, start); err != nil {
		return f, err
	}
	f.prefix = binary.BigEndian.Uint32(start)

	switch f.prefix {
	case prefix55AA:
		f.header = append(start, make([]byte, 12)...)
		if _, err := io.ReadFull(r, f.header[4:]); err != nil {
			return f, err
		}
		f.seq = binary.BigEndian.Uint32(f.header[4:8])
		f.cmd = binary.BigEndian.Uint32(f.header[8:12])
		n := binary.BigEndian.Uint32(f.header[12:16]) // includes trailer + suffix
		if n < 8 || n > maxFrameLen {
			return f, fmt.Errorf("tuya: invalid frame length %d", n)
		}
		data := make([]byte, n)
		if _, err := io.ReadFull(r, data); err != nil {
			return f, err
		}
		if binary.BigEndian.Uint32(data[n-4:]) != suffix55AA {
			return f, fmt.Errorf("tuya: missing frame suffix")
		}
		f.body = data[:n-4]

	case prefix6699:
		f.header = append(start, make([]byte, 14)...)
		if _, err := io.ReadFull(r, f.header[4:]); err != nil {
			return f, err
		}
		f.seq = binary.BigEndian.Uint32(f.header[6:10])
		f.cmd = binary.BigEndian.Uint32(f.header[10:14])
		n := binary.BigEndian.Uint32(f.header[14:18]) // iv + ciphertext + tag
		if n < 28 || n > maxFrameLen {
			return f, fmt.Errorf("tuya: invalid frame length %d", n)
		}
		data := make([]byte, n)
		if _, err := io.ReadFull(r, data); err != nil {
			return f, err
		}
		// Be lenient about whether the length field counts the suffix.
		if binary.BigEndian.Uint32(data[n-4:]) == suffix6699 {
			data = data[:n-4]
		} else {
			suf := make([]byte, 4)
			if _, err := io.ReadFull(r, suf); err != nil {
				return f, err
			}
			if binary.BigEndian.Uint32(suf) != suffix6699 {
				return f, fmt.Errorf("tuya: missing frame suffix")
			}
		}
		f.body = data

	default:
		return f, fmt.Errorf("tuya: unknown frame prefix %#08x", f.prefix)
	}
	return f, nil
}

// build55AA frames payload. hmacKey == nil means CRC32 (3.1–3.3), else HMAC-SHA256 (3.4).
func build55AA(seq, cmd uint32, payload, hmacKey []byte) []byte {
	trailer := 4
	if hmacKey != nil {
		trailer = 32
	}
	msg := make([]byte, 16, 16+len(payload)+trailer+4)
	binary.BigEndian.PutUint32(msg[0:], prefix55AA)
	binary.BigEndian.PutUint32(msg[4:], seq)
	binary.BigEndian.PutUint32(msg[8:], cmd)
	binary.BigEndian.PutUint32(msg[12:], uint32(len(payload)+trailer+4))
	msg = append(msg, payload...)
	if hmacKey != nil {
		msg = append(msg, hmacSHA256(hmacKey, msg)...)
	} else {
		msg = binary.BigEndian.AppendUint32(msg, crc32.ChecksumIEEE(msg))
	}
	return binary.BigEndian.AppendUint32(msg, suffix55AA)
}

// build6699 encrypts plaintext with AES-GCM and frames it (protocol 3.5).
func build6699(key []byte, seq, cmd uint32, plaintext []byte) ([]byte, error) {
	iv := make([]byte, 12)
	if _, err := rand.Read(iv); err != nil {
		return nil, err
	}
	header := make([]byte, 18)
	binary.BigEndian.PutUint32(header[0:], prefix6699)
	// header[4:6] reserved, zero
	binary.BigEndian.PutUint32(header[6:], seq)
	binary.BigEndian.PutUint32(header[10:], cmd)
	binary.BigEndian.PutUint32(header[14:], uint32(12+len(plaintext)+16))
	ct, err := gcmSeal(key, iv, plaintext, header[4:])
	if err != nil {
		return nil, err
	}
	msg := append(header, iv...)
	msg = append(msg, ct...)
	return binary.BigEndian.AppendUint32(msg, suffix6699), nil
}

// decodeFrame returns the decrypted payload with return code and version headers removed.
// trailer is the checksum size for 55AA frames: 4 (CRC32) or 32 (HMAC, protocol 3.4).
// key == nil means the payload is expected to be plaintext (UDP discovery on port 6666).
func decodeFrame(f frame, key []byte, trailer int) ([]byte, error) {
	if f.prefix == prefix6699 {
		if len(f.body) < 28 {
			return nil, fmt.Errorf("tuya: short frame")
		}
		pt, err := gcmOpen(key, f.body[:12], f.body[12:], f.header[4:])
		if err != nil {
			return nil, err
		}
		return stripVersionHeader(stripRetcode(pt)), nil
	}

	if len(f.body) < trailer {
		return nil, fmt.Errorf("tuya: short frame")
	}
	p := f.body[:len(f.body)-trailer]

	// Device responses usually start with a 4-byte return code. Encrypted data is a
	// multiple of 16 bytes (+15 with an outer "3.3" header), which tells them apart.
	if len(p) >= 4 && p[0] == 0 && p[1] == 0 && p[2] == 0 {
		if r := len(p) % 16; r == 4 || r == 3 || (len(p) > 4 && p[4] == '{') {
			p = p[4:]
		}
	}
	if len(p)%16 == 15 {
		p = stripVersionHeader(p) // 3.3 puts the 15-byte header outside the encryption
	}
	if len(p) == 0 || key == nil {
		return p, nil // empty ack, or no key to decrypt with
	}
	// Try to decrypt first: encrypted data starts with '{' about once in 256 messages, so
	// that alone doesn't make it plaintext. Plaintext (a few devices answer errors in plain
	// JSON) is what doesn't decrypt.
	if len(p)%16 == 0 {
		if pt, err := ecbDecrypt(key, p); err == nil {
			return stripVersionHeader(pt), nil // 3.4 puts the header inside
		}
	}
	if p[0] == '{' {
		return p, nil
	}
	return nil, ErrBadKey
}

func stripRetcode(p []byte) []byte {
	if len(p) >= 4 && p[0] == 0 && p[1] == 0 && p[2] == 0 {
		return p[4:]
	}
	return p
}

func stripVersionHeader(p []byte) []byte {
	if len(p) >= 15 && p[0] == '3' && p[1] == '.' {
		return p[15:]
	}
	return p
}

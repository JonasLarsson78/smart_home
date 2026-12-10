package tuya

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
)

// ErrBadKey is returned when a message can't be decrypted or authenticated,
// which almost always means a wrong local key or protocol version.
var ErrBadKey = errors.New("kunde inte dekryptera svaret från uttaget – fel local key eller protokollversion?")

func pkcs7Pad(b []byte) []byte {
	n := aes.BlockSize - len(b)%aes.BlockSize
	return append(append([]byte{}, b...), bytes.Repeat([]byte{byte(n)}, n)...)
}

func pkcs7Unpad(b []byte) ([]byte, error) {
	if len(b) == 0 || len(b)%aes.BlockSize != 0 {
		return nil, ErrBadKey
	}
	n := int(b[len(b)-1])
	if n == 0 || n > aes.BlockSize || n > len(b) {
		return nil, ErrBadKey
	}
	for _, c := range b[len(b)-n:] {
		if int(c) != n {
			return nil, ErrBadKey
		}
	}
	return b[:len(b)-n], nil
}

// ecbEncrypt encrypts with AES-ECB (what Tuya uses for protocol 3.1–3.4).
func ecbEncrypt(key, pt []byte, pad bool) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	if pad {
		pt = pkcs7Pad(pt)
	}
	if len(pt)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("ecb: data is not a multiple of the block size")
	}
	out := make([]byte, len(pt))
	for i := 0; i < len(pt); i += aes.BlockSize {
		block.Encrypt(out[i:i+aes.BlockSize], pt[i:i+aes.BlockSize])
	}
	return out, nil
}

func ecbDecrypt(key, ct []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	if len(ct) == 0 || len(ct)%aes.BlockSize != 0 {
		return nil, ErrBadKey
	}
	out := make([]byte, len(ct))
	for i := 0; i < len(ct); i += aes.BlockSize {
		block.Decrypt(out[i:i+aes.BlockSize], ct[i:i+aes.BlockSize])
	}
	return pkcs7Unpad(out)
}

// gcmSeal encrypts with AES-GCM (protocol 3.5). Returns ciphertext||tag.
func gcmSeal(key, iv, pt, aad []byte) ([]byte, error) {
	aead, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	return aead.Seal(nil, iv, pt, aad), nil
}

func gcmOpen(key, iv, ctTag, aad []byte) ([]byte, error) {
	aead, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	pt, err := aead.Open(nil, iv, ctTag, aad)
	if err != nil {
		return nil, ErrBadKey
	}
	return pt, nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func hmacSHA256(key, data []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(data)
	return m.Sum(nil)
}

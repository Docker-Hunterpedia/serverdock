package push

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/binary"
	"errors"
)

const (
	recordSize = 4096
	// padded is the length of every message before encryption, so that the push service
	// learns nothing from the size. A payload is at most padded-1 bytes.
	padded = 512
)

// MaxPayload is the longest payload of one message.
const MaxPayload = padded - 1

// encrypt is the aes128gcm content coding of RFC 8188 with the key derivation of RFC 8291,
// as one record. plain already holds the delimiter and the padding. sender and salt are
// fresh for each message.
func encrypt(to keys, plain []byte, sender *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	if len(salt) != 16 || len(plain)+16 >= recordSize {
		return nil, errors.New("push: the message cannot be encrypted")
	}
	shared, err := sender.ECDH(to.public)
	if err != nil {
		return nil, errors.New("push: the message cannot be encrypted")
	}
	from := sender.PublicKey().Bytes()
	info := "WebPush: info\x00" + string(to.public.Bytes()) + string(from)
	ikm, err := hkdf.Key(sha256.New, shared, to.auth, info, 32)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	// Header: salt, record size, the length of the key id and the sender's public key.
	out := append([]byte{}, salt...)
	out = binary.BigEndian.AppendUint32(out, recordSize)
	out = append(out, byte(len(from)))
	out = append(out, from...)
	return gcm.Seal(out, nonce, plain, nil), nil
}

// pad appends the delimiter of the last record (2) and zeros.
func pad(payload []byte) ([]byte, error) {
	if len(payload) > MaxPayload {
		return nil, errors.New("push: the message is too long")
	}
	out := make([]byte, padded)
	copy(out, payload)
	out[len(payload)] = 2
	return out, nil
}

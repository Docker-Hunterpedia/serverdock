package templates

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
)

// The shapes of a generated value beside plain hex. A community template was written for a
// program that expects one of them.
const (
	shapeBase64   = "base64"
	shapeHex      = "hex"
	shapePassword = "password" // lower-case letters and digits
	shapeUUID     = "uuid"
	shapeJWT      = "jwt" // a signed token whose key nobody keeps
)

func maxGenerate(shape string) int {
	switch shape {
	case "":
		return 64
	case shapeBase64, shapeHex, shapePassword, shapeUUID, shapeJWT:
		return 512
	}
	return 0
}

// source gives n bytes; a generated value is made of nothing else.
type source func(n int) ([]byte, error)

func random(n int) ([]byte, error) {
	b := make([]byte, n)
	_, err := rand.Read(b)
	return b, err
}

// zeroes stands in where a file is only read, not installed.
func zeroes(n int) ([]byte, error) { return make([]byte, n), nil }

// generate makes the secret of a variable from fresh random bytes.
func generate(v Variable) (string, error) { return v.value(random) }

func (v Variable) value(from source) (string, error) {
	n := v.Generate
	switch v.Shape {
	case shapeUUID:
		n = 16
	case shapeJWT:
		n = 32
	}
	b, err := from(n)
	if err != nil {
		return "", err
	}
	switch v.Shape {
	case "":
		return hex.EncodeToString(b), nil
	case shapeBase64:
		return base64.StdEncoding.EncodeToString(b), nil
	case shapeHex:
		return hex.EncodeToString(b)[:v.Generate], nil
	case shapePassword:
		const letters = "abcdefghijklmnopqrstuvwxyz0123456789"
		// 256 is not a multiple of 36: the first letters come a little more often, which
		// costs less than a bit over a whole password.
		for i := range b {
			b[i] = letters[int(b[i])%len(letters)]
		}
		return string(b), nil
	case shapeUUID:
		b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
		return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
	case shapeJWT:
		enc := base64.RawURLEncoding.EncodeToString
		text := enc([]byte(`{"alg":"HS256","typ":"JWT"}`)) + "." + enc([]byte(`{"iss":"serverdock","iat":1767225600,"exp":1893456000}`))
		m := hmac.New(sha256.New, b)
		m.Write([]byte(text))
		return text + "." + enc(m.Sum(nil)), nil
	}
	return "", fmt.Errorf("unknown shape %q", v.Shape)
}

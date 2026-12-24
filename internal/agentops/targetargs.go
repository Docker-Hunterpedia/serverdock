package agentops

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
)

// Kinds of backup target (backup_targets.kind, plan 0042).
const (
	TargetS3    = "s3"
	TargetLocal = "local"
	TargetSFTP  = "sftp"
)

// TargetArgs names the backup target of an op: exactly the field its Kind says. It carries the
// target's secrets to the local agent, so it is never sent to an enrolled server. They are
// Hidden from fmt, slog and json.Marshal; only the client's wire type writes them.
type TargetArgs struct {
	Kind  string           `json:"kind"`
	S3    Hidden[S3Target] `json:"s3,omitzero"`
	Local *LocalTarget     `json:"local,omitempty"`
	SFTP  *SFTPTarget      `json:"sftp,omitempty"`
}

// LocalTarget is a folder on this server.
type LocalTarget struct {
	Dir    string `json:"dir"`
	Marker string `json:"marker"` // the random id that must be in the folder
}

// SFTPTarget is a folder on an SFTP server with its pinned host key.
type SFTPTarget struct {
	Host         string         `json:"host"`
	Port         int            `json:"port"`
	User         string         `json:"user"`
	Folder       string         `json:"folder,omitempty"`
	HostKey      string         `json:"host_key"`             // "<type> <base64>"
	PrivateKey   Hidden[string] `json:"private_key,omitzero"` // secret
	Password     Hidden[string] `json:"password,omitzero"`    // secret
	AllowPrivate bool           `json:"allow_private,omitempty"`
	// Marker is the random id that must be in the folder; "": the folder is not set up yet.
	Marker string `json:"marker,omitempty"`
}

func (t TargetArgs) wire() any {
	type plain TargetArgs
	type sftp SFTPTarget
	type wireSFTP struct {
		sftp
		PrivateKey string `json:"private_key,omitempty"`
		Password   string `json:"password,omitempty"`
	}
	w := struct {
		plain
		S3   *S3Target `json:"s3,omitempty"`
		SFTP *wireSFTP `json:"sftp,omitempty"`
	}{plain: plain(t)}
	if !t.S3.IsZero() {
		s := t.S3.Get()
		w.S3 = &s
	}
	if t.SFTP != nil {
		w.SFTP = &wireSFTP{sftp(*t.SFTP), t.SFTP.PrivateKey.Get(), t.SFTP.Password.Get()}
	}
	return w
}

// Check validates the shape. Its errors never quote a value.
func (t TargetArgs) Check() error {
	set := 0
	for _, ok := range []bool{!t.S3.IsZero(), t.Local != nil, t.SFTP != nil} {
		if ok {
			set++
		}
	}
	bad := errors.New("the target does not match its kind")
	if set != 1 {
		return bad
	}
	switch {
	case t.Kind == TargetS3 && !t.S3.IsZero():
		if s := t.S3.Get(); s.Endpoint == "" || s.Bucket == "" || s.SecretKey == "" {
			return errors.New("an s3 target needs an endpoint, a bucket and a secret key")
		}
	case t.Kind == TargetLocal && t.Local != nil:
		if !strings.HasPrefix(t.Local.Dir, "/") || len(t.Local.Dir) > 1024 || t.Local.Marker == "" || len(t.Local.Marker) > 64 {
			return errors.New("a local target needs an absolute folder and its marker")
		}
	case t.Kind == TargetSFTP && t.SFTP != nil:
		s := t.SFTP
		if s.Host == "" || len(s.Host) > 253 || s.Port < 1 || s.Port > 65535 || s.User == "" || len(s.User) > 128 ||
			len(s.Folder) > 1024 || s.HostKey == "" || len(s.HostKey) > 2048 {
			return errors.New("an sftp target needs a host, a port, a user and a pinned host key")
		}
		if (s.PrivateKey.Get() == "") == (s.Password.Get() == "") || len(s.PrivateKey.Get()) > 4096 || len(s.Password.Get()) > 1024 {
			return errors.New("an sftp target needs either a key or a password")
		}
	default:
		return bad
	}
	return nil
}

// String names the kind and the place, never a secret.
func (t TargetArgs) String() string {
	switch {
	case !t.S3.IsZero():
		return "target{" + t.S3.Get().String() + "}"
	case t.Local != nil:
		return "target{local " + t.Local.Dir + "}"
	case t.SFTP != nil:
		return "target{" + t.SFTP.String() + "}"
	}
	return "target{}"
}

// GoString, Format and LogValue print String.
func (t TargetArgs) GoString() string           { return t.String() }
func (t TargetArgs) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, t.String()) }
func (t TargetArgs) LogValue() slog.Value       { return slog.StringValue(t.String()) }

// String, GoString, Format and LogValue keep the key and the password out of logs and errors.
func (t SFTPTarget) String() string {
	return fmt.Sprintf("sftp %s@%s:%d", t.User, t.Host, t.Port)
}
func (t SFTPTarget) GoString() string           { return t.String() }
func (t SFTPTarget) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, t.String()) }
func (t SFTPTarget) LogValue() slog.Value       { return slog.StringValue(t.String()) }

// TargetSecret is what backup_targets.secret holds, as JSON, sealed with AAD
// "backup_targets/<id>/secret". The support bundle reads it, so the format is fixed here. The
// values are Hidden: json.Marshal writes null for them, and only Plaintext writes them.
type TargetSecret struct {
	Kind       string         `json:"kind"`
	SecretKey  Hidden[string] `json:"secret_key,omitzero"`  // s3
	PrivateKey Hidden[string] `json:"private_key,omitzero"` // sftp
	Password   Hidden[string] `json:"password,omitzero"`    // sftp
}

// Plaintext is the JSON to seal, and for nothing else.
func (s TargetSecret) Plaintext() ([]byte, error) {
	return json.Marshal(struct {
		Kind       string `json:"kind"`
		SecretKey  string `json:"secret_key,omitempty"`
		PrivateKey string `json:"private_key,omitempty"`
		Password   string `json:"password,omitempty"`
	}{s.Kind, s.SecretKey.Get(), s.PrivateKey.Get(), s.Password.Get()})
}

// String, GoString, Format and LogValue keep the values out of logs and errors.
func (s TargetSecret) String() string             { return "target secret (" + s.Kind + ", hidden)" }
func (s TargetSecret) GoString() string           { return s.String() }
func (s TargetSecret) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, s.String()) }
func (s TargetSecret) LogValue() slog.Value       { return slog.StringValue(s.String()) }

package agentops

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net/http"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// MySQL's authority is read out of its own container, whose files are not trusted: a
// certificate is passed on, and nothing else that may lie under that name.
func TestDBCaReadOfAContainer(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	secret := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: []byte("secret")})

	var file []byte
	var kind byte
	r, _ := portsRigOps(t)
	id := r.fd.containers[0].ID
	mux := http.NewServeMux()
	mux.HandleFunc("GET /containers/"+id+"/archive", func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Query().Get("path") != "/var/lib/mysql/ca.pem" || file == nil {
			http.Error(w, `{"message":"no such file"}`, http.StatusNotFound)
			return
		}
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		h := &tar.Header{Name: "ca.pem", Typeflag: kind, Size: int64(len(file)), Mode: 0o644}
		if kind == tar.TypeSymlink {
			h.Size, h.Linkname = 0, "ca-key.pem"
		}
		_ = tw.WriteHeader(h)
		if h.Size > 0 {
			_, _ = tw.Write(file)
		}
		_ = tw.Close()
		_, _ = w.Write(b.Bytes())
	})
	r.fd.extra = mux
	r.fd.containers[0].Labels = ours(nil)
	ctx := context.Background()

	if _, err := r.cl.DBCaRead(ctx, id); !IsCode(err, agent.CodeNotFound) {
		t.Fatal("no file:", err)
	}
	file, kind = cert, tar.TypeReg
	if got, err := r.cl.DBCaRead(ctx, id); err != nil || got != string(cert) {
		t.Fatal(got, err)
	}
	for name, c := range map[string]struct {
		file []byte
		kind byte
	}{
		"a key":               {secret, tar.TypeReg},
		"a certificate + key": {append(bytes.Clone(cert), secret...), tar.TypeReg},
		"a link":              {cert, tar.TypeSymlink},
		"text":                {[]byte("root:x:0:0"), tar.TypeReg},
		"too long":            {[]byte(strings.Repeat(string(cert), 100)), tar.TypeReg},
	} {
		file, kind = c.file, c.kind
		if got, err := r.cl.DBCaRead(ctx, id); !IsCode(err, agent.CodeConflict) || got != "" {
			t.Error(name, got, err)
		}
	}
	if _, err := r.cl.DBCaRead(ctx, strings.Repeat("9", 64)); err == nil {
		t.Error("a container that is not ours was read")
	}
}

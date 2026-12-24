// Package sftptest is an SSH server with an SFTP subsystem for tests of the backup targets
// (plan 0042). It is imported only by tests.
package sftptest

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"strconv"
	"sync"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// Server serves dir over SFTP to the user "backup" with Password or Authorized.
type Server struct {
	Dir      string
	Password string
	// Authorized is the public key that may sign in (authorized_keys line).
	Authorized ssh.PublicKey
	// Handle, if set, serves the sftp subsystem instead of a real SFTP server.
	Handle func(ch io.ReadWriteCloser)

	Host string
	Port int
	// HostKey is the server's key as a target pins it, "<type> <base64>".
	HostKey string

	ln    net.Listener
	mu    sync.Mutex
	conns []net.Conn
	// Sessions counts accepted sign-ins.
	Sessions int
}

// Start listens on 127.0.0.1.
func Start(s *Server) (*Server, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return nil, err
	}
	pub := signer.PublicKey()
	s.HostKey = pub.Type() + " " + base64.StdEncoding.EncodeToString(pub.Marshal())
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
			if s.Password != "" && c.User() == "backup" && string(pw) == s.Password {
				return nil, nil
			}
			return nil, errors.New("no")
		},
		PublicKeyCallback: func(c ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			if s.Authorized != nil && c.User() == "backup" && string(k.Marshal()) == string(s.Authorized.Marshal()) {
				return nil, nil
			}
			return nil, errors.New("no")
		},
	}
	cfg.AddHostKey(signer)
	s.ln, err = net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	host, port, _ := net.SplitHostPort(s.ln.Addr().String())
	s.Host = host
	s.Port, _ = strconv.Atoi(port)
	go func() {
		for {
			c, err := s.ln.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.conns = append(s.conns, c)
			s.mu.Unlock()
			go s.serve(c, cfg)
		}
	}()
	return s, nil
}

func (s *Server) serve(c net.Conn, cfg *ssh.ServerConfig) {
	defer c.Close()
	_, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		return
	}
	s.mu.Lock()
	s.Sessions++
	s.mu.Unlock()
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		ch, creqs, err := nc.Accept()
		if err != nil {
			return
		}
		go func() {
			defer ch.Close()
			for r := range creqs {
				ok := r.Type == "subsystem" && len(r.Payload) > 4 && string(r.Payload[4:]) == "sftp"
				_ = r.Reply(ok, nil)
				if !ok {
					continue
				}
				if s.Handle != nil {
					s.Handle(ch)
					return
				}
				srv, err := sftp.NewServer(ch, sftp.WithServerWorkingDirectory(s.Dir))
				if err == nil {
					_ = srv.Serve()
				}
				return
			}
		}()
	}
}

// Cut drops every connection, as a broken network does.
func (s *Server) Cut() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.conns {
		_ = c.Close()
	}
	s.conns = nil
}

// Close stops the server.
func (s *Server) Close() {
	_ = s.ln.Close()
	s.Cut()
}

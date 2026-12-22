package deploy

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/registry"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Registry credentials (plan 0005 step 6): registries.list, registries.set and
// registries.delete, and the resolver the runner asks for each pull.
//
// BUILT, NOT REGISTERED in step 6; step 7 registers the actions and wires the
// resolver into the runner.
//
// One row per registry host. The host column holds the key policy.RegistryKey
// produces: the host exactly as ParseRef reads it from a reference, lowercase and
// with its port ("reg.example.com:5000"), or "docker.io" for any Docker Hub name.
// The secret is the BARE PASSWORD (or token), sealed with the AAD
// "registries/<host>/secret"; deploy.Secrets reads it back the same way to hide it.
// A credential is only ever built for the host of the image being pulled, sent as
// one X-Registry-Auth header on that one image_pull, and never stored by Docker.

const (
	// MinRegistrySecret is the shortest password accepted: a 1-byte password would
	// blank every occurrence of that byte and bloat every log it passes through.
	MinRegistrySecret = 8
	// MaxRegistrySecret and MaxRegistryUser bound the inputs; the encoded header must
	// also fit dockerapi.MaxRegistryAuth (checked when the credential is saved).
	MaxRegistrySecret = 2048
	MaxRegistryUser   = 128
	// registryLookupBound bounds the DNS lookup of one registry host.
	registryLookupBound = 5 * time.Second
	// hubServerAddress is the serveraddress Docker Hub's credentials carry (the
	// daemon's IndexServerAddress; recorded in plan 0005 Revision 3).
	hubServerAddress = "https://index.docker.io/v1/"
)

// RegistryOut is one registry as registries.list shows it. The secret is never
// part of it, nor its length.
type RegistryOut struct {
	Host         string `json:"host" doc:"the registry host as it appears in image references, lowercase, with its port; Docker Hub is docker.io"`
	Username     string `json:"username,omitempty"`
	HasSecret    bool   `json:"has_secret" doc:"whether a password is stored (it is never returned)"`
	AllowPrivate bool   `json:"allow_private" doc:"this registry may resolve to a private or this host's own address"`
	UpdatedAt    string `json:"updated_at"`
	// Servers are the enrolled servers this registry's credentials may be sent to, besides this one.
	Servers []string `json:"servers" doc:"the enrolled servers the registry's credentials may be sent to; this server always may. Empty: this server only"`
}

// RegistrySetServersIn is the input of registries.set_servers.
type RegistrySetServersIn struct {
	Host    string   `json:"host" doc:"the registry host as registries.list shows it"`
	Servers []string `json:"servers" doc:"the enrolled servers the registry's credentials may be sent to (at most 16); replaces the list; empty: this server only"`
}

// Validate implements actions.Validator.
func (in RegistrySetServersIn) Validate() error {
	if _, err := policy.RegistryKey(in.Host); err != nil {
		return err
	}
	if len(in.Servers) > 16 {
		return errors.New("at most 16 servers")
	}
	for _, n := range in.Servers {
		if !servers.ValidName(n) {
			return servers.ErrBadName
		}
	}
	return nil
}

// RegistrySetServersOut is the output of registries.set_servers.
type RegistrySetServersOut struct {
	Host    string   `json:"host"`
	Servers []string `json:"servers"`
}

// RegistriesOut is the output of registries.list.
type RegistriesOut struct {
	Registries []RegistryOut `json:"registries"`
}

// RegistrySetIn is the input of registries.set.
type RegistrySetIn struct {
	Host         string `json:"host" doc:"the registry host as it appears in image references, with its port when it has one (ghcr.io, reg.example.com:5000); docker.io, index.docker.io and registry-1.docker.io are Docker Hub"`
	Username     string `json:"username,omitempty" doc:"needed with a password"`
	Secret       string `json:"secret,omitempty" sd:"secret" doc:"the password or access token (8 to 2048 bytes); it is sealed with the master key and never returned"`
	KeepSecret   bool   `json:"keep_secret,omitempty" doc:"keep the stored password unchanged (the username may be changed); without it, no secret means no credential: the registry is stored anonymous"`
	AllowPrivate bool   `json:"allow_private,omitempty" doc:"let this registry resolve to a private-range or this host's own address; loopback still needs --allow-loopback-registry"`
}

// RegistrySetOut is the output of registries.set.
type RegistrySetOut struct {
	Registry RegistryOut `json:"registry"`
	Notice   string      `json:"notice,omitempty"`
}

// RegistryDeleteIn is the input of registries.delete.
type RegistryDeleteIn struct {
	Host string `json:"host"`
}

// RegistryDeleteOut is the output of registries.delete.
type RegistryDeleteOut struct {
	Host string `json:"host"`
}

func okText(s string, max int) bool {
	if s == "" || len(s) > max || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || r == 0x7f || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			return false
		}
	}
	return true
}

// Validate implements actions.Validator. It never echoes the username or the secret.
func (in RegistrySetIn) Validate() error {
	key, err := policy.RegistryKey(in.Host)
	if err != nil {
		return err
	}
	if in.KeepSecret && in.Secret != "" {
		return errors.New("keep_secret and a new secret together: choose one")
	}
	if in.Secret == "" {
		if in.Username != "" && !in.KeepSecret {
			return errors.New("a username needs a password (or keep_secret)")
		}
		if in.Username != "" && (!okText(in.Username, MaxRegistryUser) || strings.Contains(in.Username, ":")) {
			return errors.New("username must be 1 to 128 printable characters without ':'")
		}
		return nil
	}
	if in.Username == "" {
		return errors.New("a password needs a username")
	}
	if !okText(in.Username, MaxRegistryUser) || strings.Contains(in.Username, ":") {
		return errors.New("username must be 1 to 128 printable characters without ':'")
	}
	if len(in.Secret) < MinRegistrySecret {
		return errors.New("the password must be at least 8 bytes (a shorter one would hide too much of every log)")
	}
	if !okText(in.Secret, MaxRegistrySecret) {
		return errors.New("the password must be 8 to 2048 bytes of printable text")
	}
	if _, err := registryAuth(key, in.Username, in.Secret); err != nil {
		return err
	}
	return nil
}

// registryAuth builds the X-Registry-Auth value for a credential: the base64url
// of {"username","password","serveraddress"}. It refuses a credential whose header
// would not fit the agent's limit. Its errors never carry the credential.
func registryAuth(key, user, password string) (string, error) {
	addr := key
	if key == policy.HubKey {
		addr = hubServerAddress
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false) // "<", ">" and "&" in a password stay one byte each
	if err := enc.Encode(map[string]string{"username": user, "password": password, "serveraddress": addr}); err != nil {
		return "", errors.New("the credential could not be encoded")
	}
	auth := base64.URLEncoding.EncodeToString(bytes.TrimSpace(buf.Bytes()))
	if !dockerapi.ValidRegistryAuth(auth) {
		return "", errors.New("the username and password are too long to send to a registry (the header is limited to 4 KiB)")
	}
	return auth, nil
}

// Validate implements actions.Validator.
func (in RegistryDeleteIn) Validate() error {
	_, err := policy.RegistryKey(in.Host)
	return err
}

// RegistryError is a refusal or a failure of the resolver. Its text names the
// registry and an address at most, never a credential. Transient is a failure
// worth another attempt (a lookup that failed); a refusal is not.
type RegistryError struct {
	Msg       string
	Transient bool
}

func (e *RegistryError) Error() string { return e.Msg }

// RegistryResolver reads the registry rows. The runner asks it for each pull
// (ForPull); registries.set asks it to check a host (CheckHost). Nothing is
// cached: the row, the lookup and the secret are read for each call.
type RegistryResolver struct {
	DB  *store.Store
	Box *secretbox.Box
	// AllowLoopback is --allow-loopback-registry.
	AllowLoopback bool
	// Lookup resolves a host name; nil means the system resolver. HostAddrs lists
	// this host's own interface addresses; nil means policy.HostInterfaceAddrs.
	// Both exist for tests.
	Lookup    func(ctx context.Context, host string) ([]netip.Addr, error)
	HostAddrs func() ([]netip.Addr, error)
}

func (r *RegistryResolver) lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{a}, nil // a literal needs no lookup
	}
	ctx, cancel := context.WithTimeout(ctx, registryLookupBound)
	defer cancel()
	if r.Lookup != nil {
		return r.Lookup(ctx, host)
	}
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// CheckHost resolves the host of key and checks every address (rule 10). Docker
// Hub is not resolved here: it is a fixed public service, and the daemon connects
// to its own built-in endpoint, not to a name an operator chose. A failed lookup
// is a transient RegistryError; a blocked address is a refusal.
func (r *RegistryResolver) CheckHost(ctx context.Context, key string, allowPrivate bool) error {
	if key == policy.HubKey {
		return nil
	}
	name, ok := policy.RegistryHostName(key)
	if !ok {
		return &RegistryError{Msg: "the registry host is not valid"}
	}
	addrs, err := r.lookup(ctx, name)
	if err != nil || len(addrs) == 0 {
		return &RegistryError{Msg: "registry " + shownHost(key) + " could not be looked up (is the name right, and is DNS reachable?)", Transient: true}
	}
	hostAddrs := r.HostAddrs
	if hostAddrs == nil {
		hostAddrs = policy.HostInterfaceAddrs
	}
	own, err := hostAddrs()
	if err != nil {
		return &RegistryError{Msg: "this host's own addresses could not be read, so registry " + shownHost(key) + " could not be checked", Transient: true}
	}
	if err := policy.CheckRegistryAddrs(key, addrs, policy.RegistryAddrOptions{AllowPrivate: allowPrivate, AllowLoopback: r.AllowLoopback, HostAddrs: own}); err != nil {
		return &RegistryError{Msg: err.Error()}
	}
	return nil
}

func shownHost(h string) string { return agent.CleanText(h, 64) }

// ForPull returns the X-Registry-Auth value for pulling ref ("" when no credential
// is stored for the image's registry), after checking the registry's addresses.
// The credential is for the host of the reference only: never a default, never
// another host's. An image on Docker Hub uses the "docker.io" row. allowPrivate is that
// row's allow_private (false when there is no row): the caller passes it to the agent,
// which checks the addresses again as its own server resolves them.
func (r *RegistryResolver) ForPull(ctx context.Context, ref string) (auth string, allowPrivate bool, err error) {
	pr, err := policy.ParseRef(ref)
	if err != nil {
		return "", false, &RegistryError{Msg: "the image reference is not valid"}
	}
	key := policy.RegistryKeyOfRef(pr)
	var user sql.NullString
	var ct []byte
	var allow int
	err = r.DB.R.QueryRowContext(ctx, `SELECT username, secret, allow_private FROM registries WHERE host = ?`, key).Scan(&user, &ct, &allow)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, r.CheckHost(ctx, key, false)
	}
	if err != nil {
		return "", false, &RegistryError{Msg: "the registry settings could not be read", Transient: true}
	}
	if err := r.CheckHost(ctx, key, allow == 1); err != nil {
		return "", false, err
	}
	if ct == nil {
		return "", allow == 1, nil // an anonymous entry: only allow_private
	}
	if r.Box == nil || !user.Valid {
		return "", false, &RegistryError{Msg: "the registry credential cannot be read right now (the master key or the stored password)"}
	}
	pw, err := r.Box.Open(registryAAD(key), ct)
	if err != nil {
		return "", false, &RegistryError{Msg: "the registry credential cannot be read right now (the master key or the stored password)"}
	}
	auth, err = registryAuth(key, user.String, string(pw))
	if err != nil {
		return "", false, &RegistryError{Msg: "the registry credential cannot be used"}
	}
	return auth, allow == 1, nil
}

func registryAAD(key string) string { return "registries/" + key + "/secret" }

// Credential is the stored credential and allow_private of one registry key, for the
// tag-listing client (internal/registry). A key with no row returns the zero value: no
// credential, allow_private false. The password is read for the one request and never
// logged or kept.
func (r *RegistryResolver) Credential(ctx context.Context, key string) (registry.Cred, error) {
	var user sql.NullString
	var ct []byte
	var allow int
	err := r.DB.R.QueryRowContext(ctx, `SELECT username, secret, allow_private FROM registries WHERE host = ?`, key).Scan(&user, &ct, &allow)
	if errors.Is(err, sql.ErrNoRows) {
		return registry.Cred{}, nil
	}
	if err != nil {
		return registry.Cred{}, err
	}
	c := registry.Cred{AllowPrivate: allow == 1}
	if ct == nil || r.Box == nil || !user.Valid {
		return c, nil
	}
	pw, err := r.Box.Open(registryAAD(key), ct)
	if err != nil {
		return registry.Cred{AllowPrivate: c.AllowPrivate}, nil // unreadable: anonymous, not a failure
	}
	c.Username, c.Password = user.String, string(pw)
	return c, nil
}

// ---- actions ----

// RegistryDeps are what the registry actions need.
type RegistryDeps struct {
	Resolver *RegistryResolver
	Now      func() time.Time
	Log      *slog.Logger
	// Servers edits the servers a registry's credentials may go to. Nil: registries.set_servers
	// answers that remote servers are off.
	Servers *servers.Registry
}

type registryActions struct {
	RegistryDeps
	db *store.Store
}

// RegisterRegistryActions registers registries.list, registries.set and
// registries.delete. NOT called by the server yet (step 7 does it). It panics on a
// missing resolver or database.
func RegisterRegistryActions(r *actions.Registry, deps RegistryDeps) {
	if deps.Resolver == nil || deps.Resolver.DB == nil {
		panic("deploy: RegisterRegistryActions needs a resolver with a database")
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Log == nil {
		deps.Log = slog.New(slog.DiscardHandler)
	}
	a := &registryActions{RegistryDeps: deps, db: deps.Resolver.DB}
	actions.Register(r, actions.Def[actions.None, RegistriesOut]{
		Name: "registries.list", Summary: "The registries with stored settings: host, username, whether a password is stored (never the password) and allow_private.",
		Risk: actions.RiskRead, Scope: actions.ScopeWrite,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (RegistriesOut, error) { return a.list(ctx) },
	})
	actions.Register(r, actions.Def[RegistrySetIn, RegistrySetOut]{
		Name: "registries.set", Summary: "Store or replace the credentials and the allow_private setting of one registry host. The host is resolved and its addresses checked first. The password is sealed and never returned.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin,
		Target: func(in RegistrySetIn) string { return in.Host },
		Execute: func(ctx context.Context, _ actions.Call, in RegistrySetIn) (RegistrySetOut, error) {
			return a.set(ctx, in)
		},
	})
	actions.Register(r, actions.Def[RegistrySetServersIn, RegistrySetServersOut]{
		Name: "registries.set_servers", Summary: "Choose the enrolled servers a registry's credentials may be sent to. With none listed they go to this server only. The audit record names the servers, never the credential.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(in RegistrySetServersIn) string { return in.Host },
		Execute: func(ctx context.Context, _ actions.Call, in RegistrySetServersIn) (RegistrySetServersOut, error) {
			return a.setServers(ctx, in)
		},
	})
	actions.Register(r, actions.Def[RegistryDeleteIn, RegistryDeleteOut]{
		Name: "registries.delete", Summary: "Remove the stored credentials and settings of a registry host. Later pulls from it send no credentials.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin,
		Target: func(in RegistryDeleteIn) string { return in.Host },
		Execute: func(ctx context.Context, _ actions.Call, in RegistryDeleteIn) (RegistryDeleteOut, error) {
			return a.delete(ctx, in)
		},
	})
}

func errRegistryUnreadable() error {
	return actions.Unavailable("the registry credentials cannot be stored or read right now (the master key)")
}

func (a *registryActions) list(ctx context.Context) (RegistriesOut, error) {
	rows, err := a.db.R.QueryContext(ctx, `SELECT host, username, secret IS NOT NULL, allow_private, updated_at FROM registries ORDER BY host`)
	if err != nil {
		return RegistriesOut{}, err
	}
	defer rows.Close()
	out := RegistriesOut{Registries: []RegistryOut{}}
	for rows.Next() {
		var r RegistryOut
		var user sql.NullString
		var has, allow int
		if err := rows.Scan(&r.Host, &user, &has, &allow, &r.UpdatedAt); err != nil {
			return RegistriesOut{}, err
		}
		r.Username, r.HasSecret, r.AllowPrivate = user.String, has == 1, allow == 1
		out.Registries = append(out.Registries, r)
	}
	if err := rows.Err(); err != nil {
		return RegistriesOut{}, err
	}
	for i := range out.Registries {
		if out.Registries[i].Servers, err = servers.RegistryServers(ctx, a.db.R, out.Registries[i].Host); err != nil {
			return RegistriesOut{}, err
		}
	}
	return out, nil
}

func (a *registryActions) setServers(ctx context.Context, in RegistrySetServersIn) (RegistrySetServersOut, error) {
	if a.Servers == nil {
		return RegistrySetServersOut{}, actions.Unavailable("remote servers are off: start ServerDock with --agent-listen and --agent-san first")
	}
	key, err := policy.RegistryKey(in.Host)
	if err != nil {
		return RegistrySetServersOut{}, actions.InvalidInput("%v", err)
	}
	names, err := a.Servers.SetRegistryServers(ctx, key, in.Servers)
	switch {
	case errors.Is(err, servers.ErrNoRegistry):
		return RegistrySetServersOut{}, actions.NotFound("no registry %q is stored", key)
	case errors.Is(err, servers.ErrNotFound):
		return RegistrySetServersOut{}, actions.NotFound("no such server")
	case err != nil:
		return RegistrySetServersOut{}, actions.InvalidInput("%v", err)
	}
	if names == nil {
		names = []string{}
	}
	return RegistrySetServersOut{Host: key, Servers: names}, nil
}

func (a *registryActions) set(ctx context.Context, in RegistrySetIn) (RegistrySetOut, error) {
	key, err := policy.RegistryKey(in.Host)
	if err != nil {
		return RegistrySetOut{}, actions.InvalidInput("%v", err)
	}
	box := a.Resolver.Box
	if (in.Secret != "" || in.KeepSecret) && box == nil {
		return RegistrySetOut{}, errRegistryUnreadable()
	}
	// The host is resolved and every address checked BEFORE anything is stored, so a
	// registry that points at a blocked address is refused with its reason. A failed
	// lookup is refused too (the entry would be unusable); the pull checks again.
	if err := a.Resolver.CheckHost(ctx, key, in.AllowPrivate); err != nil {
		var re *RegistryError
		if errors.As(err, &re) && re.Transient {
			return RegistrySetOut{}, actions.Unavailable("%s", re.Msg)
		}
		return RegistrySetOut{}, actions.InvalidInput("%v", err)
	}
	stamp := a.Now().UTC().Format(timeLayout)
	var out RegistryOut
	err = a.db.WriteTx(ctx, func(tx *sql.Tx) error {
		var curUser sql.NullString
		var curSecret []byte
		err := tx.QueryRowContext(ctx, `SELECT username, secret FROM registries WHERE host = ?`, key).Scan(&curUser, &curSecret)
		exists := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var user, secret any
		switch {
		case in.KeepSecret:
			if curSecret == nil {
				return actions.InvalidInput("keep_secret: no password is stored for this registry")
			}
			secret = curSecret
			u := curUser.String
			if in.Username != "" {
				u = in.Username
			}
			user = u
		case in.Secret != "":
			ct, err := box.Seal(registryAAD(key), []byte(in.Secret))
			if err != nil {
				return errRegistryUnreadable()
			}
			user, secret = in.Username, ct
		}
		allow := 0
		if in.AllowPrivate {
			allow = 1
		}
		if exists {
			_, err = tx.ExecContext(ctx, `UPDATE registries SET username = ?, secret = ?, allow_private = ?, updated_at = ? WHERE host = ?`, user, secret, allow, stamp, key)
		} else {
			_, err = tx.ExecContext(ctx, `INSERT INTO registries(host, username, secret, allow_private, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`, key, user, secret, allow, stamp, stamp)
		}
		if err != nil {
			return err
		}
		out = RegistryOut{Host: key, HasSecret: secret != nil, AllowPrivate: in.AllowPrivate, UpdatedAt: stamp}
		if u, ok := user.(string); ok {
			out.Username = u
		}
		return nil
	})
	if err != nil {
		var ue *actions.UserError
		if errors.As(err, &ue) {
			return RegistrySetOut{}, err
		}
		a.Log.Error("registries: set failed", "err", err.Error()) // a database error: it holds no credential
		return RegistrySetOut{}, errors.New("the registry could not be saved")
	}
	return RegistrySetOut{Registry: out, Notice: "Saved. It applies to the next pull."}, nil
}

func (a *registryActions) delete(ctx context.Context, in RegistryDeleteIn) (RegistryDeleteOut, error) {
	key, err := policy.RegistryKey(in.Host)
	if err != nil {
		return RegistryDeleteOut{}, actions.InvalidInput("%v", err)
	}
	err = a.db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM registries WHERE host = ?`, key)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return actions.NotFound("no settings are stored for registry %s", shownHost(key))
		}
		return nil
	})
	var ue *actions.UserError
	switch {
	case errors.As(err, &ue):
		return RegistryDeleteOut{}, err
	case err != nil:
		return RegistryDeleteOut{}, errors.New("the registry could not be deleted")
	}
	return RegistryDeleteOut{Host: key}, nil
}

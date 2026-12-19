package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// RC values that mean something to the callers (same numbers the bash version used).
const (
	RCConnect = 255 // could not connect / no exit status (ssh's own code)
	RCTimeout = 124 // the local timeout fired (timeout(1)'s code)
)

// maxOutput caps what one command may return: the checks read a df or a few lines.
const maxOutput = 4 << 20

// Pool keeps one SSH connection per alias for the length of a run. Jump hosts are pooled
// too, so a PVE node used as ProxyJump and as a check target is dialled once.
//
// Host keys are always verified against known_hosts, read-only: an unknown or changed key
// is a connection error (unlike `StrictHostKeyChecking accept-new`, monitora never learns a key;
// connect once with ssh to add a new host).
type Pool struct {
	Config         *SSHConfig
	KnownHosts     []string      // files; the first missing one is skipped
	ConnectTimeout time.Duration // SSH_TIMEOUT (wins over ConnectTimeout in the file, as -o did)

	// Skipped counts known_hosts lines with a key type x/crypto cannot read (e.g. the
	// post-quantum ssh-mldsa44-ed25519): they are left out, and a host known only by such a
	// key cannot be verified (its connection fails).
	Skipped int

	once    sync.Once
	hostKey ssh.HostKeyCallback
	hkErr   error

	mu    sync.Mutex
	conns map[string]*conn
}

type conn struct {
	ready  chan struct{}
	client *ssh.Client
	err    error
}

func (p *Pool) callback() (ssh.HostKeyCallback, error) {
	p.once.Do(func() {
		var files []string
		for _, f := range p.KnownHosts {
			if _, err := os.Stat(f); err == nil {
				files = append(files, f)
			}
		}
		if len(files) == 0 {
			p.hkErr = errors.New("no known_hosts file: monitora only connects to known hosts")
			return
		}
		p.hostKey, p.Skipped, p.hkErr = loadKnownHosts(files)
	})
	return p.hostKey, p.hkErr
}

// Client returns the connection for alias, dialling it the first time. A failed dial is
// remembered for the rest of the run, so twenty guests of a dead node cost one timeout.
func (p *Pool) Client(ctx context.Context, alias string) (*ssh.Client, error) {
	p.mu.Lock()
	if p.conns == nil {
		p.conns = map[string]*conn{}
	}
	c, ok := p.conns[alias]
	if !ok {
		c = &conn{ready: make(chan struct{})}
		p.conns[alias] = c
		p.mu.Unlock()
		c.client, c.err = p.dial(ctx, alias, 0)
		close(c.ready)
		return c.client, c.err
	}
	p.mu.Unlock()
	select {
	case <-c.ready:
		return c.client, c.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Close closes every connection (call at the end of the run).
func (p *Pool) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		select {
		case <-c.ready:
			if c.client != nil {
				c.client.Close()
			}
		default:
		}
	}
	p.conns = nil
}

func (p *Pool) dial(ctx context.Context, alias string, depth int) (*ssh.Client, error) {
	if depth > 3 {
		return nil, fmt.Errorf("%s: ProxyJump loop", alias)
	}
	h := p.Config.Lookup(alias)
	cb, err := p.callback()
	if err != nil {
		return nil, err
	}
	signers := loadSigners(h.IdentityFiles)
	if len(signers) == 0 {
		return nil, fmt.Errorf("%s: no usable private key", alias)
	}
	usr := h.User
	if usr == "" {
		if u, err := user.Current(); err == nil {
			usr = u.Username
		}
	}
	addr := net.JoinHostPort(h.HostName, strconv.Itoa(h.Port))
	// the name looked up in known_hosts: HostKeyAlias as is (OpenSSH adds no port to it),
	// otherwise host or [host]:port
	keyName := addr
	if h.HostKeyAlias != "" {
		keyName = net.JoinHostPort(h.HostKeyAlias, "22")
	}
	cfg := &ssh.ClientConfig{
		User:              usr,
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(signers...)},
		HostKeyAlgorithms: knownAlgorithms(cb, keyName),
		HostKeyCallback: func(_ string, remote net.Addr, key ssh.PublicKey) error {
			// knownhosts wants a TCP address; through a jump host it may not be one, and
			// only the name is matched anyway
			if _, ok := remote.(*net.TCPAddr); !ok {
				remote = &net.TCPAddr{IP: net.IPv4zero}
			}
			return cb(keyName, remote, key)
		},
		Timeout: p.ConnectTimeout,
	}

	timeout := p.ConnectTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	dctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var raw net.Conn
	if j := h.ProxyJump; j != "" && !strings.EqualFold(j, "none") {
		if strings.Contains(j, ",") || strings.Contains(j, "@") || strings.Contains(j, ":") {
			return nil, fmt.Errorf("%s: only a single ProxyJump alias is supported (%q)", alias, j)
		}
		jc, err := p.Client(ctx, j)
		if err != nil {
			return nil, fmt.Errorf("%s: jump %s: %w", alias, j, err)
		}
		raw, err = jc.DialContext(dctx, "tcp", addr)
		if err != nil {
			return nil, fmt.Errorf("%s: via %s: %w", alias, j, err)
		}
	} else {
		network := "tcp"
		switch h.AddressFamily {
		case "inet":
			network = "tcp4"
		case "inet6":
			network = "tcp6"
		}
		d := net.Dialer{Timeout: timeout}
		raw, err = d.DialContext(dctx, network, addr)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", alias, err)
		}
	}
	// the handshake gets the same timeout as the connect (a channel through a jump host
	// has no deadlines, so the connection is closed from outside if it stalls)
	type hs struct {
		cc    ssh.Conn
		chans <-chan ssh.NewChannel
		reqs  <-chan *ssh.Request
		err   error
	}
	res := make(chan hs, 1)
	go func() {
		cc, chans, reqs, err := ssh.NewClientConn(raw, addr, cfg)
		res <- hs{cc, chans, reqs, err}
	}()
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case r := <-res:
		if r.err != nil {
			raw.Close()
			return nil, fmt.Errorf("%s: %w", alias, r.err)
		}
		return ssh.NewClient(r.cc, r.chans, r.reqs), nil
	case <-t.C:
		raw.Close()
		return nil, fmt.Errorf("%s: ssh handshake timed out after %s", alias, timeout)
	}
}

// knownAlgorithms asks known_hosts which key types it holds for name, so the server is asked
// for one of those (otherwise a host with ed25519 on file that offers ecdsa first fails as a
// mismatch). Nothing on file: nil, and the callback then rejects the unknown host.
func knownAlgorithms(cb ssh.HostKeyCallback, name string) []string {
	err := cb(name, &net.TCPAddr{IP: net.IPv4zero}, probeKey{})
	var ke *knownhosts.KeyError
	if !errors.As(err, &ke) || len(ke.Want) == 0 {
		return nil
	}
	var algs []string
	add := func(a ...string) {
		for _, x := range a {
			for _, y := range algs {
				if x == y {
					goto next
				}
			}
			algs = append(algs, x)
		next:
		}
	}
	for _, k := range ke.Want {
		switch t := k.Key.Type(); t {
		case ssh.KeyAlgoRSA:
			add(ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA)
		default:
			add(t)
		}
	}
	return algs
}

// probeKey is a key no host has, used to read what known_hosts expects.
type probeKey struct{}

func (probeKey) Type() string                          { return "vigia-probe" }
func (probeKey) Marshal() []byte                       { return []byte("vigia-probe") }
func (probeKey) Verify([]byte, *ssh.Signature) error   { return errors.New("probe") }
func (probeKey) String() string                        { return "vigia-probe" }
func (k probeKey) Equal(o ssh.PublicKey) bool          { _, ok := o.(probeKey); return ok }
func (probeKey) MarshalWithAlgo(string) ([]byte, bool) { return nil, false }

func loadSigners(files []string) []ssh.Signer {
	if len(files) == 0 {
		if home, err := os.UserHomeDir(); err == nil {
			for _, n := range []string{"id_ed25519", "id_ecdsa", "id_rsa"} {
				files = append(files, filepath.Join(home, ".ssh", n))
			}
		}
	}
	var out []ssh.Signer
	for _, f := range files {
		b, err := os.ReadFile(f) // #nosec G304 -- IdentityFile from the operator's ssh config
		if err != nil {
			continue
		}
		s, err := ssh.ParsePrivateKey(b)
		if err != nil { // encrypted or unknown: ssh would ask; monitora runs unattended
			continue
		}
		out = append(out, s)
	}
	return out
}

// Run runs cmd on alias through its pooled connection. stdout is returned; stderr is
// dropped (as the bash version's callers did). rc is the remote exit status, RCConnect when
// the connection failed and RCTimeout when timeout fired (the session is then torn down).
func (p *Pool) Run(ctx context.Context, alias, cmd string, timeout time.Duration) ([]byte, int, error) {
	cl, err := p.Client(ctx, alias)
	if err != nil {
		return nil, RCConnect, err
	}
	s, err := cl.NewSession()
	if err != nil {
		return nil, RCConnect, fmt.Errorf("%s: session: %w", alias, err)
	}
	defer s.Close()
	var out bytes.Buffer
	s.Stdout = &limitWriter{w: &out, n: maxOutput}
	s.Stderr = io.Discard
	if err := s.Start(cmd); err != nil {
		return nil, RCConnect, fmt.Errorf("%s: start: %w", alias, err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Wait() }()
	var timer <-chan time.Time
	if timeout > 0 {
		t := time.NewTimer(timeout)
		defer t.Stop()
		timer = t.C
	}
	select {
	case err = <-done:
	case <-timer:
		_ = s.Signal(ssh.SIGKILL)
		s.Close()
		return out.Bytes(), RCTimeout, fmt.Errorf("%s: timed out after %s", alias, timeout)
	case <-ctx.Done():
		s.Close()
		return out.Bytes(), RCTimeout, ctx.Err()
	}
	if err == nil {
		return out.Bytes(), 0, nil
	}
	var ee *ssh.ExitError
	if errors.As(err, &ee) {
		return out.Bytes(), ee.ExitStatus(), nil
	}
	return out.Bytes(), RCConnect, fmt.Errorf("%s: %w", alias, err)
}

type limitWriter struct {
	w io.Writer
	n int
}

func (l *limitWriter) Write(b []byte) (int, error) {
	n := len(b)
	if l.n <= 0 {
		return n, nil
	}
	if len(b) > l.n {
		b = b[:l.n]
	}
	l.n -= len(b)
	_, err := l.w.Write(b)
	return n, err
}

// loadKnownHosts reads the files keeping only the entries x/crypto can parse (knownhosts.New
// rejects a whole file over one unknown key type). The kept lines go through a private temp
// file, removed at once.
func loadKnownHosts(files []string) (ssh.HostKeyCallback, int, error) {
	var keep bytes.Buffer
	skipped := 0
	for _, f := range files {
		b, err := os.ReadFile(f) // #nosec G304 -- the operator's known_hosts
		if err != nil {
			return nil, 0, err
		}
		for _, line := range strings.Split(string(b), "\n") {
			t := strings.TrimSpace(line)
			if t == "" || strings.HasPrefix(t, "#") {
				continue
			}
			if _, _, _, _, _, err := ssh.ParseKnownHosts([]byte(t)); err != nil {
				skipped++
				continue
			}
			keep.WriteString(t + "\n")
		}
	}
	tmp, err := os.CreateTemp("", "monitora-known-hosts-*")
	if err != nil {
		return nil, 0, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(keep.Bytes()); err != nil {
		tmp.Close()
		return nil, 0, err
	}
	if err := tmp.Close(); err != nil {
		return nil, 0, err
	}
	cb, err := knownhosts.New(tmp.Name())
	return cb, skipped, err
}

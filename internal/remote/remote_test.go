package remote

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestSSHConfigLookup(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config")
	_ = os.WriteFile(p, []byte(`# fleet
Host node1
  HostName node1.example.org
  Port 44400
  User root
  IdentityFile ~/.ssh/key_a
Host vm-* !vm-skip
  HostName 192.0.2.10
  ProxyJump node1
  User=admin
  StrictHostKeyChecking accept-new
Host vm-two
  HostKeyAlias alias-two
  Port 2222
Host *
  IdentityFile ~/.ssh/key_b
  AddressFamily inet
`), 0o600)
	c, err := ParseSSHConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	n := c.Lookup("node1")
	if n.HostName != "node1.example.org" || n.Port != 44400 || n.User != "root" || len(n.IdentityFiles) != 2 || n.AddressFamily != "inet" {
		t.Errorf("node1 = %+v", n)
	}
	v := c.Lookup("vm-two")
	if v.HostName != "192.0.2.10" || v.ProxyJump != "node1" || v.User != "admin" || v.Port != 2222 || v.HostKeyAlias != "alias-two" {
		t.Errorf("vm-two = %+v", v)
	}
	if s := c.Lookup("vm-skip"); s.HostName != "vm-skip" || s.Port != 22 {
		t.Errorf("negated pattern matched: %+v", s)
	}
	_ = os.WriteFile(p, []byte("Host x\n  ProxyCommand nc %h %p\n"), 0o600)
	if _, err := ParseSSHConfig(p); err == nil {
		t.Error("ProxyCommand must be refused, not ignored")
	}
}

// TestGuardCommand pins the remote wrapper to the bash version's string.
func TestGuardCommand(t *testing.T) {
	got := GuardCommand("lxc/127.conf", "INNER", Settings{PVELockWait: 20, PVEProbeTimeout: 5})
	want := `mkdir -p -m 0700 /run/bolha-watch && [ ! -L /run/bolha-watch/pve.lock ] || exit 75; exec 9>/run/bolha-watch/pve.lock; flock -w 20 9 || exit 75; timeout -k 2 5 cat /etc/pve/local/lxc/127.conf >/dev/null 2>&1; r=$?; [ $r -ge 124 ] && exit 75; INNER; r=$?; [ $r -eq 124 ] && r=76; exit $r`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestQMOutData(t *testing.T) {
	out, err := QMOutData(`{"exitcode":1,"exited":1,"out-data":"line\n"}`)
	if err != nil || out != "line\n" {
		t.Errorf("got %q %v", out, err)
	}
	if out, err := QMOutData(`{"exitcode":0,"exited":1}`); err != nil || out != "" {
		t.Errorf("no out-data: %q %v", out, err)
	}
	for _, bad := range []string{"", "QEMU guest agent is not running", "[1]"} {
		if _, err := QMOutData(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

// ---------------------------------------------------------------- an SSH server for tests

type testServer struct {
	addr    string
	hostKey ssh.Signer
	mu      sync.Mutex
	conns   int
}

// newServer answers "exec" with: "exit N" (status N), "echo X" (prints X), "sleep" (hangs);
// and forwards direct-tcpip (so it can be a ProxyJump).
func newServer(t *testing.T, clientKey ssh.PublicKey) *testServer {
	t.Helper()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	hk, _ := ssh.NewSignerFromKey(priv)
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if string(k.Marshal()) == string(clientKey.Marshal()) {
			return nil, nil
		}
		return nil, fmt.Errorf("denied")
	}}
	cfg.AddHostKey(hk)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	s := &testServer{addr: ln.Addr().String(), hostKey: hk}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.conns++
			s.mu.Unlock()
			go s.serve(c, cfg)
		}
	}()
	return s
}

// connections is how many connections the server took, read under its lock.
func (s *testServer) connections() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conns
}

func (s *testServer) serve(c net.Conn, cfg *ssh.ServerConfig) {
	_, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		switch nc.ChannelType() {
		case "session":
			ch, creqs, _ := nc.Accept()
			go func() {
				for r := range creqs {
					if r.Type != "exec" {
						r.Reply(false, nil)
						continue
					}
					cmd := string(r.Payload[4:])
					r.Reply(true, nil)
					go run(ch, cmd)
				}
			}()
		case "direct-tcpip":
			var p struct {
				Host     string
				Port     uint32
				OrigHost string
				OrigPort uint32
			}
			if ssh.Unmarshal(nc.ExtraData(), &p) != nil {
				nc.Reject(ssh.ConnectionFailed, "bad")
				continue
			}
			up, err := net.Dial("tcp", net.JoinHostPort(p.Host, strconv.Itoa(int(p.Port))))
			if err != nil {
				nc.Reject(ssh.ConnectionFailed, err.Error())
				continue
			}
			ch, r2, _ := nc.Accept()
			go ssh.DiscardRequests(r2)
			go func() { io.Copy(ch, up); ch.Close() }()
			go func() { io.Copy(up, ch); up.Close() }()
		default:
			nc.Reject(ssh.UnknownChannelType, "no")
		}
	}
}

func run(ch ssh.Channel, cmd string) {
	status := 0
	switch {
	case strings.HasPrefix(cmd, "exit "):
		status, _ = strconv.Atoi(strings.TrimPrefix(cmd, "exit "))
	case strings.HasPrefix(cmd, "echo "):
		fmt.Fprintln(ch, strings.TrimPrefix(cmd, "echo "))
	case cmd == "sleep":
		time.Sleep(5 * time.Second)
	}
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, uint32(status))
	ch.SendRequest("exit-status", false, b)
	ch.Close()
}

func setup(t *testing.T) (*Pool, *testServer, *testServer, string) {
	t.Helper()
	dir := t.TempDir()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(priv)
	block, _ := ssh.MarshalPrivateKey(priv, "")
	keyFile := filepath.Join(dir, "id")
	_ = os.WriteFile(keyFile, pem.EncodeToMemory(block), 0o600)
	jump := newServer(t, signer.PublicKey())
	target := newServer(t, signer.PublicKey())
	jh, jp, _ := net.SplitHostPort(jump.addr)
	th, tp, _ := net.SplitHostPort(target.addr)
	cfg := fmt.Sprintf("Host jump\n HostName %s\n Port %s\n User t\n IdentityFile %s\nHost behind\n HostName %s\n Port %s\n User t\n IdentityFile %s\n ProxyJump jump\nHost direct\n HostName %s\n Port %s\n User t\n IdentityFile %s\nHost unknown\n HostName %s\n Port %s\n User t\n IdentityFile %s\n HostKeyAlias nobody\n",
		jh, jp, keyFile, th, tp, keyFile, th, tp, keyFile, th, tp, keyFile)
	_ = os.WriteFile(filepath.Join(dir, "config"), []byte(cfg), 0o600)
	kh := fmt.Sprintf("[%s]:%s %s[%s]:%s %s[%s]:%s ssh-mldsa44-ed25519 AAAAunknowntype\n",
		jh, jp, ssh.MarshalAuthorizedKey(jump.hostKey.PublicKey()), th, tp, ssh.MarshalAuthorizedKey(target.hostKey.PublicKey()), th, tp)
	_ = os.WriteFile(filepath.Join(dir, "known_hosts"), []byte(kh), 0o600)
	sc, err := ParseSSHConfig(filepath.Join(dir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	p := &Pool{Config: sc, KnownHosts: []string{filepath.Join(dir, "known_hosts")}, ConnectTimeout: 3 * time.Second}
	t.Cleanup(p.Close)
	return p, jump, target, dir
}

func TestPoolRun(t *testing.T) {
	p, jump, target, _ := setup(t)
	ctx := context.Background()
	out, rc, err := p.Run(ctx, "direct", "echo hello", time.Second)
	if err != nil || rc != 0 || string(out) != "hello\n" {
		t.Fatalf("echo: %q rc=%d err=%v", out, rc, err)
	}
	if _, rc, err := p.Run(ctx, "direct", "exit 3", time.Second); rc != 3 || err != nil {
		t.Errorf("exit 3: rc=%d err=%v", rc, err)
	}
	if _, rc, _ := p.Run(ctx, "direct", "sleep", 200*time.Millisecond); rc != RCTimeout {
		t.Errorf("timeout: rc=%d", rc)
	}
	// one connection per alias for the whole run
	for i := 0; i < 3; i++ {
		p.Run(ctx, "direct", "exit 0", time.Second)
	}
	if n := target.connections(); n != 1 {
		t.Errorf("target got %d connections, want 1", n)
	}
	// through the jump host
	out, rc, err = p.Run(ctx, "behind", "echo via", time.Second)
	if err != nil || rc != 0 || string(out) != "via\n" || jump.connections() != 1 {
		t.Errorf("jump: %q rc=%d err=%v jumpconns=%d", out, rc, err, jump.connections())
	}
	// a host with no key on file is refused (known_hosts is enforced, never learned)
	if _, rc, err := p.Run(ctx, "unknown", "exit 0", time.Second); rc != RCConnect || err == nil {
		t.Errorf("unknown host key accepted: rc=%d", rc)
	}
	if p.Skipped != 1 {
		t.Errorf("skipped %d unparseable known_hosts lines, want 1", p.Skipped)
	}
}

func TestPVEStuck(t *testing.T) {
	p, _, _, _ := setup(t)
	logged := 0
	r := &Runner{Pool: p, Settings: Settings{RunTimeout: time.Second, PVELockWait: 20, PVEProbeTimeout: 5, PVEExecTimeout: 60},
		Log: func(string, ...any) { logged++ }}
	// the test server cannot run the guard; give the node a command that exits 75 directly
	res := r.pveExec(context.Background(), "direct", "exit 75")
	if res.RC != RCStuck || !r.Stuck("direct") || logged != 1 {
		t.Fatalf("75 must mark the node: %+v stuck=%v", res, r.Stuck("direct"))
	}
	g, _ := r.Target("lxc:direct:101")
	if res := g.Run(context.Background(), "true"); res.RC != RCStuck {
		t.Errorf("guests of a stuck node must skip: %+v", res)
	}
	if _, err := r.Target("lxc:direct:abc"); err == nil {
		t.Error("bad vmid accepted")
	}
}

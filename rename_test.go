package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/config"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/vfile"
)

// TestThreeXLayoutRefused: 3.x's layout as production has it (watch.env with the old names and
// VIGIA_CONFIG, conf/vigia.yaml) stops every command with what to rename (decision 0012), never
// a value, and a real run still says so on the channels the old files name (rule 13).
func TestThreeXLayoutRefused(t *testing.T) {
	healthy := true
	srv, masto, _ := fakeMasto(t, &healthy)
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	_ = os.MkdirAll(filepath.Join(dir, "conf"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "conf", "vigia.yaml"), []byte(yamlBody(srv.URL, "")), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "watch.env"), []byte("MASTODON_TOKEN=v4lu3\nVIGIA_LOG=-\nVIGIA_CONFIG="+filepath.Join(dir, "conf", "vigia.yaml")+"\n"), 0o600)
	for _, args := range [][]string{{"config"}, {"serve"}, {"ack", "runner", "disk", "/"}, {"run", "--dry-run"}, {"run"}} {
		out, code := cli(t, dir, args...)
		if code == 0 || !strings.Contains(out, "watch.env is no longer read since 4.0: rename it to worker.env") || strings.Contains(out, "v4lu3") {
			t.Errorf("%v: %d %q", args, code, out)
		}
	}
	if m := masto(); len(m) != 1 || !strings.Contains(m[0], "monitora.yaml recusado e sem cópia boa") {
		t.Errorf("the refused start did not alert: %q", m)
	}

	// worker.env in place, the file still under its old name: each place names the move
	_ = os.Remove(filepath.Join(dir, "watch.env"))
	_ = os.WriteFile(filepath.Join(dir, "worker.env"), []byte("MONITORA_LOG=-\n"), 0o600)
	if out, code := cli(t, dir, "config"); code != 2 || !strings.Contains(out, "conf/vigia.yaml is: vigia.yaml is no longer read since 4.0: move it to "+filepath.Join(dir, "config", "monitora.yaml")) {
		t.Errorf("conf/vigia.yaml: %d %q", code, out)
	}
	_ = os.MkdirAll(filepath.Join(dir, "config"), 0o700) // `mv conf config` without the rename
	_ = os.Link(filepath.Join(dir, "conf", "vigia.yaml"), filepath.Join(dir, "config", "vigia.yaml"))
	if out, code := cli(t, dir, "config"); code != 2 || !strings.Contains(out, "config/vigia.yaml is: vigia.yaml is no longer read since 4.0: move it to") {
		t.Errorf("config/vigia.yaml: %d %q", code, out)
	}
	_ = os.Remove(filepath.Join(dir, "config", "vigia.yaml"))
	_ = os.WriteFile(filepath.Join(dir, "worker.env"), []byte("MONITORA_LOG=-\nMONITORA_CONFIG="+filepath.Join(dir, "conf", "vigia.yaml")+"\n"), 0o600)
	if out, code := cli(t, dir, "config"); code == 0 || !strings.Contains(out, "vigia.yaml is no longer read since 4.0: rename it to monitora.yaml") {
		t.Errorf("MONITORA_CONFIG naming vigia.yaml: %d %q", code, out)
	}

	// 4.0's layout: DIR/config/monitora.yaml is found without MONITORA_CONFIG
	_ = os.WriteFile(filepath.Join(dir, "worker.env"), []byte("MONITORA_LOG=-\n"), 0o600)
	_ = os.MkdirAll(filepath.Join(dir, vfile.ConfigDir), 0o700)
	_ = os.Rename(filepath.Join(dir, "conf", "vigia.yaml"), filepath.Join(dir, vfile.ConfigDir, vfile.Name))
	if p := vfile.Path(dir, nil); p != filepath.Join(dir, "config", "monitora.yaml") {
		t.Fatalf("default path %s", p)
	}
	if out, code := cli(t, dir, "config"); code != 0 || !strings.Contains(out, filepath.Join(dir, "config", "monitora.yaml")) {
		t.Errorf("config/monitora.yaml: %d %q", code, out)
	}
}

// TestProvidersFileOldNames: a providers file whose client_id_env or client_secret_env names a
// 3.x variable stops serve and `monitora user`, naming the key and the 4.0 name; the central
// platform's VIGIA_CENTRAL_* names are not monitora's.
func TestProvidersFileOldNames(t *testing.T) {
	if err := checkProvidersEnv(""); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "auth.yaml")
	write := func(id, secret string) {
		_ = os.WriteFile(p, []byte("auth:\n  providers:\n    - {id: local, type: local}\n    - {id: vigia, type: oidc, issuer: https://id.example, client_id_env: "+id+", client_secret_env: "+secret+"}\n"), 0o600)
	}
	write("VIGIA_LOGIN_CLIENT_ID", "VIGIA_SSO_SECRET")
	err := checkProvidersEnv(p)
	if err == nil || !strings.Contains(err.Error(), "auth.providers.vigia.client_id_env names VIGIA_LOGIN_CLIENT_ID, no longer read since 4.0: name MONITORA_LOGIN_CLIENT_ID") ||
		!strings.Contains(err.Error(), "client_secret_env names VIGIA_SSO_SECRET, no longer read since 4.0: name MONITORA_SSO_SECRET") {
		t.Fatalf("old names: %v", err)
	}
	write("MONITORA_LOGIN_CLIENT_ID", "VIGIA_CENTRAL_LOGIN")
	if err := checkProvidersEnv(p); err != nil {
		t.Fatalf("4.0 names: %v", err)
	}
}

// TestEnvExamples: the env file examples parse as monitora reads them and name no 3.x variable,
// and the layout's examples exist under 0004's names (config, auth, panel.env, worker.env).
func TestEnvExamples(t *testing.T) {
	for _, f := range []string{"worker.env.example", "panel.env.example", ".env.example"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := config.ParseEnvFile(f); err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			k, _, ok := strings.Cut(strings.TrimLeft(strings.TrimSpace(line), "# "), "=")
			if ok && config.RenamedTo(k) != "" {
				t.Errorf("%s names %s (4.0: %s)", f, k, config.RenamedTo(k))
			}
		}
	}
	for _, f := range []string{"config.example.yaml", "auth.example.yaml"} {
		if _, err := os.Stat(f); err != nil {
			t.Error(err)
		}
	}
	if err := checkProvidersEnv("auth.example.yaml"); err != nil {
		t.Error(err)
	}
}

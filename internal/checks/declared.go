package checks

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/config"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/i18n"
)

// Spec is one [[check]] of checks.toml: a generic check (unit, port, http, dig, cert)
// attached to some hosts. ok/bad override the message ({placeholders} are listed per type in
// checks.toml.example); everything else has a default.
type Spec struct {
	CheckName   string   `toml:"name" yaml:"name"`                           // the CHECK column and the state key
	Type        string   `toml:"type" yaml:"type"`                           // unit | port | http | dig | cert
	Hosts       []string `toml:"hosts" yaml:"hosts"`                         // inventory labels or aliases ("local" = the runner, "*" = all)
	Subject     string   `toml:"subject" yaml:"subject,omitempty"`           // default per type
	OK          string   `toml:"ok" yaml:"ok,omitempty"`                     // message template when fine
	Bad         string   `toml:"bad" yaml:"bad,omitempty"`                   // message template when not
	MinDuration string   `toml:"min_duration" yaml:"min_duration,omitempty"` // hold before alerting (e.g. "20m"); default 0

	Units []string `toml:"units" yaml:"units,omitempty"` // unit: systemd units (one observation each)

	Port  int    `toml:"port" yaml:"port,omitempty"`   // port: listening TCP port; dig: DNS server port (53)
	Label string `toml:"label" yaml:"label,omitempty"` // port: {name} in the message

	URL      string `toml:"url" yaml:"url,omitempty"`           // http: fetched by the runner
	Status   int    `toml:"status" yaml:"status,omitempty"`     // http: the status that is fine (0 = any below 400)
	Contains string `toml:"contains" yaml:"contains,omitempty"` // http: text the body must contain
	Extract  string `toml:"extract" yaml:"extract,omitempty"`   // http: regexp whose matches fill {extract}
	Fail     bool   `toml:"fail" yaml:"fail,omitempty"`         // http: a status >= 400 replaces {body} with "HTTP <code>" (curl -f)
	Timeout  string `toml:"timeout" yaml:"timeout,omitempty"`   // http/cert connect: default 15s

	Server string `toml:"server" yaml:"server,omitempty"` // dig: resolver to ask (default 127.0.0.1)
	Query  string `toml:"query" yaml:"query,omitempty"`   // dig: name to resolve
	QType  string `toml:"qtype" yaml:"qtype,omitempty"`   // dig: record type (default A)

	File    string `toml:"file" yaml:"file,omitempty"`         // cert: PEM certificate on the host (openssl over the target)
	Connect string `toml:"connect" yaml:"connect,omitempty"`   // cert: host:port the runner dials with TLS instead
	MinDays int    `toml:"min_days" yaml:"min_days,omitempty"` // cert: fine while it expires in at least this many days (14)

	minDur  int64
	timeout time.Duration
	extract *regexp.Regexp
}

type file struct {
	Check []Spec `toml:"check"`
}

var (
	// never a leading - or + (it would read as an option), never a ".." in a path
	safeWord = regexp.MustCompile(`^[A-Za-z0-9@._:][A-Za-z0-9@._:+-]*$`)
	safePath = regexp.MustCompile(`^/[A-Za-z0-9/._+-]+$`)
)

// LoadSpecs reads checks.toml. A missing file means no declared checks.
func LoadSpecs(path string) ([]Check, error) {
	specs, err := ReadSpecs(path)
	if err != nil {
		return nil, err
	}
	return FromSpecs(path, specs)
}

// ReadSpecs decodes checks.toml as written (for `config import`); a missing file is none.
func ReadSpecs(path string) ([]Spec, error) {
	var f file
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	md, err := toml.DecodeFile(path, &f)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	if und := md.Undecoded(); len(und) > 0 {
		return nil, fmt.Errorf("%s: unknown setting %s", path, und[0])
	}
	return f.Check, nil
}

// FromSpecs validates declared checks (from checks.toml or vigia.yaml) and returns them in
// order. where names the source in errors.
func FromSpecs(where string, specs []Spec) ([]Check, error) {
	var out []Check
	for i := range specs {
		s := specs[i]
		if err := s.validate(); err != nil {
			return nil, fmt.Errorf("%s: check %d (%s): %v", where, i+1, s.CheckName, err)
		}
		out = append(out, &s)
	}
	return out, nil
}

func (s *Spec) validate() error {
	if !safeWord.MatchString(s.CheckName) {
		return errors.New("name is required (letters, digits, ._-)")
	}
	if len(s.Hosts) == 0 {
		return errors.New(`hosts is required (labels, aliases, "local" or "*")`)
	}
	if s.MinDuration != "" {
		d, err := config.ParseDuration(s.MinDuration)
		if err != nil {
			return err
		}
		s.minDur = d
	}
	s.timeout = 15 * time.Second
	if s.Timeout != "" {
		d, err := time.ParseDuration(s.Timeout)
		if err != nil || d <= 0 {
			return fmt.Errorf("bad timeout %q", s.Timeout)
		}
		s.timeout = d
	}
	switch s.Type {
	case "unit":
		if len(s.Units) == 0 {
			return errors.New("units is required")
		}
		for _, u := range s.Units {
			if !safeWord.MatchString(u) {
				return fmt.Errorf("bad unit name %q", u)
			}
		}
	case "port":
		if s.Port < 1 || s.Port > 65535 {
			return errors.New("port is required")
		}
		if s.Label == "" {
			s.Label = "port"
		}
		s.def(fmt.Sprintf("port_%d", s.Port))
	case "http":
		if !strings.HasPrefix(s.URL, "https://") && !strings.HasPrefix(s.URL, "http://") {
			return errors.New("url must be http(s)://")
		}
		if s.Extract != "" {
			re, err := regexp.Compile(s.Extract)
			if err != nil {
				return fmt.Errorf("extract: %v", err)
			}
			s.extract = re
		}
		s.def("http")
	case "dig":
		if s.Server == "" {
			s.Server = "127.0.0.1"
		}
		if s.Port == 0 {
			s.Port = 53
		}
		if s.QType == "" {
			s.QType = "A"
		}
		for _, w := range []string{s.Server, s.Query, s.QType} {
			if !safeWord.MatchString(w) {
				return fmt.Errorf("server, query and qtype must be plain names (%q)", w)
			}
		}
		s.def("resolve")
	case "cert":
		if (s.File == "") == (s.Connect == "") {
			return errors.New("cert needs exactly one of file or connect")
		}
		if s.File != "" && (!safePath.MatchString(s.File) || strings.Contains(s.File, "..")) {
			return fmt.Errorf("bad file path %q", s.File)
		}
		if s.Connect != "" {
			if _, _, err := net.SplitHostPort(s.Connect); err != nil {
				return fmt.Errorf("connect must be host:port")
			}
		}
		if s.MinDays == 0 {
			s.MinDays = 14
		}
		s.def("cert")
	default:
		return fmt.Errorf("unknown type %q (unit, port, http, dig, cert)", s.Type)
	}
	return nil
}

func (s *Spec) def(subject string) {
	if s.Subject == "" {
		s.Subject = subject
	}
}

// Name is the check's name.
func (s *Spec) Name() string { return s.CheckName }

// Applies says whether the check runs on h (label or alias listed, or "*").
func (s *Spec) Applies(h *Host) bool {
	for _, x := range s.Hosts {
		if x == "*" || x == h.Label || x == h.Alias {
			return true
		}
	}
	return false
}

func (s *Spec) msg(lang i18n.Lang, bad bool, vars map[string]string) string {
	t := s.OK
	key := s.Type + ".ok"
	if bad {
		t, key = s.Bad, s.Type+".bad"
	}
	if t == "" {
		t = lang.Raw(key)
	}
	return i18n.Fill(t, vars)
}

func (s *Spec) report(h *Host, subject string, bad bool, vars map[string]string) {
	h.Report(Obs{Check: s.CheckName, Subject: subject, Bad: bad, Msg: s.msg(h.Lang, bad, vars), MinDur: s.minDur})
}

// Run measures h.
func (s *Spec) Run(ctx context.Context, h *Host) {
	if h.Skip || !s.Applies(h) {
		return
	}
	switch s.Type {
	case "unit":
		for _, u := range s.Units {
			r := h.T.Run(ctx, "systemctl is-active "+u+" 2>/dev/null")
			st := strings.NewReplacer("\r", "", "\n", "").Replace(r.Out)
			shown := st
			if shown == "" {
				shown = h.Lang.T("unit.unknown")
			}
			subj := "unit_" + u
			if s.Subject != "" && len(s.Units) == 1 {
				subj = s.Subject
			}
			s.report(h, subj, st != "active", map[string]string{"unit": u, "state": shown})
		}
	case "port":
		r := h.T.Run(ctx, `ss -ltn 2>/dev/null | awk 'NR>1{print $4}'`)
		listening := false
		for _, l := range strings.Split(r.Out, "\n") {
			if strings.HasSuffix(strings.TrimSpace(l), ":"+strconv.Itoa(s.Port)) {
				listening = true
			}
		}
		s.report(h, s.Subject, !listening, map[string]string{"name": s.Label, "port": strconv.Itoa(s.Port)})
	case "http":
		bad, vars := s.fetch(ctx)
		s.report(h, s.Subject, bad, vars)
	case "dig":
		cmd := fmt.Sprintf(`dig +time=3 +tries=2 +dnssec @%s -p %d %s %s 2>&1 | grep -E "status:|flags:" | head -2 | tr "\n" " "`,
			s.Server, s.Port, s.Query, s.QType)
		r := h.T.Run(ctx, cmd)
		out := r.Out
		if r.Err != nil {
			h.Warn(s.CheckName, "%s", h.Lang.T("warn.cmd", "dig", h.Label))
			h.Unmeasured = h.Unmeasured[:len(h.Unmeasured)-1] // bash still reported it as BAD
			out = ""
		}
		shown := out
		if shown == "" {
			shown = h.Lang.T("dig.noanswer")
		}
		s.report(h, s.Subject, !DigOK(out), map[string]string{"name": s.Query, "server": s.Server, "port": strconv.Itoa(s.Port), "out": shown})
	case "cert":
		days := ""
		if s.File != "" {
			cmd := `e=$(openssl x509 -enddate -noout -in ` + s.File + ` 2>/dev/null | cut -d= -f2); [ -n "$e" ] && echo $(( ($(date -d "$e" +%s) - $(date +%s)) / 86400 ))`
			r := h.T.Run(ctx, cmd)
			days = strings.NewReplacer("\r", "", "\n", "").Replace(r.Out)
		} else {
			days = s.dialDays(ctx)
		}
		n, err := strconv.Atoi(days)
		shown := days
		if shown == "" {
			shown = "?"
		}
		s.report(h, s.Subject, err != nil || n < s.MinDays, map[string]string{"days": shown, "file": s.File, "connect": s.Connect})
	}
}

// DigOK is the unbound test: status NOERROR and the AD flag in the flags line.
func DigOK(out string) bool {
	return strings.Contains(out, "status: NOERROR") && digAD.MatchString(out)
}

var digAD = regexp.MustCompile(`flags:[^;]* ad`)

// httpClient does what curl did: verified TLS, no redirects followed.
func (s *Spec) httpClient() *http.Client {
	return &http.Client{
		Timeout: s.timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
			Proxy:           http.ProxyFromEnvironment,
		},
	}
}

var spaces = regexp.MustCompile(`\s+`)

// Squeeze is tr -s '[:space:]' ' ' on the body (trailing newlines dropped first, as $(...) did).
func Squeeze(b string) string {
	return spaces.ReplaceAllString(strings.TrimRight(b, "\n"), " ")
}

func cutRunes(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

// fetch runs the http check: bad when the request failed, the status is not the expected
// one, or the body lacks the text.
func (s *Spec) fetch(ctx context.Context) (bool, map[string]string) {
	shown := RedactURL(s.URL)
	vars := map[string]string{"url": strings.TrimPrefix(strings.TrimPrefix(shown, "https://"), "http://"), "code": "000", "body": "", "extract": ""}
	// an error quotes the URL: never let its userinfo or query (tokens) reach a channel
	redact := func(e error) string {
		m := e.Error()
		var ue *url.Error // the client quotes the URL (password masked, query kept): rebuild it
		if errors.As(e, &ue) {
			m = fmt.Sprintf("%s %q: %v", ue.Op, shown, ue.Err)
		}
		return strings.ReplaceAll(m, s.URL, shown)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.URL, nil)
	if err != nil {
		vars["body"] = cutRunes(Squeeze(redact(err)), 120)
		return true, vars
	}
	req.Header.Set("User-Agent", "monitora")
	resp, err := s.httpClient().Do(req) // #nosec G107 -- the operator's configured URL
	if err != nil {
		vars["body"] = cutRunes(Squeeze(redact(err)), 120)
		return true, vars
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	body := Squeeze(string(b))
	vars["code"] = fmt.Sprintf("%03d", resp.StatusCode)
	if s.extract != nil {
		vars["extract"] = strings.Join(s.extract.FindAllString(body, -1), "\n")
	}
	bad := false
	if s.Status != 0 {
		bad = resp.StatusCode != s.Status
	} else {
		bad = resp.StatusCode >= 400
	}
	if s.Contains != "" && !strings.Contains(body, s.Contains) {
		bad = true
	}
	if s.Fail && resp.StatusCode >= 400 {
		body = fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	vars["body"] = cutRunes(body, 120)
	return bad, vars
}

// RedactURL drops the userinfo and the query (where tokens live) from a URL shown in a
// message: scheme://host/path.
func RedactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "(bad url)"
	}
	u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
	return u.String()
}

// dialDays connects with TLS and returns the days until the leaf certificate expires
// ("" when it could not connect or verify).
func (s *Spec) dialDays(ctx context.Context) string {
	host, _, _ := net.SplitHostPort(s.Connect)
	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: s.timeout}, Config: &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}}
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	c, err := d.DialContext(ctx, "tcp", s.Connect)
	if err != nil {
		return ""
	}
	defer c.Close()
	certs := c.(*tls.Conn).ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return ""
	}
	return strconv.FormatInt(int64(time.Until(certs[0].NotAfter)/time.Second)/86400, 10)
}

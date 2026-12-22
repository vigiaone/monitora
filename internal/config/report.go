package config

import (
	"strings"

	"gitlab.gutocarvalho.net/open/base/goweb/report"
)

// The settings of reporting to the central platform (vigia; the main package's report.go
// sends). They plug in through init; removing reporting deletes this file with the other
// report.go files and the Reporting line in Config.

func init() {
	loads = append(loads, func(c *Config, get func(k, def string) string) error {
		c.CentralURL = strings.TrimSpace(get("MONITORA_CENTRAL_URL", ""))
		c.CentralTokenEnv = strings.TrimSpace(get("MONITORA_CENTRAL_TOKEN_ENV", ""))
		c.Instance = get("MONITORA_INSTANCE_NAME", "")
		return c.Central().Check("settings.vigia_central")
	})
}

// Reporting is the platform's settings in Config (embedded).
type Reporting struct {
	CentralURL      string // MONITORA_CENTRAL_URL (off when empty)
	CentralTokenEnv string // MONITORA_CENTRAL_TOKEN_ENV: the name of the variable with the token (VIGIA_CENTRAL_*)
	Instance        string // MONITORA_INSTANCE_NAME: how the platform names this installation (default: the host name)
}

// Central is the platform's settings (zero: reporting off).
func (c *Config) Central() report.Settings {
	return report.Settings{URL: c.CentralURL, TokenEnv: c.CentralTokenEnv}
}

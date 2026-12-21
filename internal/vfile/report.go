package vfile

// vigia.yaml's part of reporting to the central platform (vigia; the main package's report.go
// sends). It plugs in through init; removing reporting deletes this file with the other
// report.go files and the ReportSettings line in Settings.

func init() {
	settingVars = append(settingVars, func(s Settings, set func(k string, v *string)) {
		if v := s.VigiaCentral; v != nil {
			set("VIGIA_CENTRAL_URL", v.URL)
			set("VIGIA_CENTRAL_TOKEN_ENV", v.TokenEnv)
		}
		set("VIGIA_INSTANCE_NAME", s.Instance)
	})
}

// ReportSettings is settings.vigia_central and settings.instance (inline in Settings).
type ReportSettings struct {
	// The central platform, as the family's other apps: the token only by variable name.
	VigiaCentral *struct {
		URL      *string `yaml:"url,omitempty"`       // VIGIA_CENTRAL_URL
		TokenEnv *string `yaml:"token_env,omitempty"` // VIGIA_CENTRAL_TOKEN_ENV
	} `yaml:"vigia_central,omitempty"`
	Instance *string `yaml:"instance,omitempty"` // VIGIA_INSTANCE_NAME
}

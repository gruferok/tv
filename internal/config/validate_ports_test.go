package config

import "testing"

// Все три порта проверяются диапазоном 1..65535, а не только apiPort
// (ревью 2026-10-29, C11).
func TestValidatePortRanges(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*Config)
	}{
		{"apiPort=0", func(c *Config) { c.HTTP.APIPort = 0 }},
		{"hlsPort=0", func(c *Config) { c.HTTP.HLSPort = 0 }},
		{"filesPort=70000", func(c *Config) { c.HTTP.FilesPort = 70000 }},
		{"hlsPort=-1", func(c *Config) { c.HTTP.HLSPort = -1 }},
	}
	for _, tc := range cases {
		c := Default()
		c.Path = ""
		tc.mut(c)
		if err := c.Validate(); err == nil {
			t.Errorf("%s: Validate() не отклонил конфиг", tc.name)
		}
	}
}

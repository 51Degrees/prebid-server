package config

import (
	"bytes"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTDLVerifyDefaults(t *testing.T) {
	cfg, _ := newDefaultConfig(t)

	cmpBools(t, "tdl_verify.enabled", true, cfg.TDLVerify.Enabled)
	cmpInts(t, "tdl_verify.refresh_interval_seconds", 3600, cfg.TDLVerify.RefreshIntervalSeconds)
	cmpInts(t, "tdl_verify.no_headers_lifetime_seconds", 86400, cfg.TDLVerify.NoHeadersLifetimeSeconds)
	cmpInts(t, "tdl_verify.max_list_bytes", 4194304, cfg.TDLVerify.MaxListBytes)
	cmpInts(t, "tdl_verify.max_fetches_per_cycle", 10000, cfg.TDLVerify.MaxFetchesPerCycle)
}

func TestTDLVerifyFromFile(t *testing.T) {
	v := viper.New()
	SetupViper(v, "", bidderInfos)
	v.Set("gdpr.default_value", "0")
	v.SetConfigType("yaml")
	require.NoError(t, v.ReadConfig(bytes.NewBuffer([]byte(`
tdl_verify:
  enabled: false
  refresh_interval_seconds: 600
  no_headers_lifetime_seconds: 7200
  max_list_bytes: 65536
  max_fetches_per_cycle: 500
`))))
	cfg, err := New(v, bidderInfos, mockNormalizeBidderName)
	require.NoError(t, err)

	cmpBools(t, "tdl_verify.enabled", false, cfg.TDLVerify.Enabled)
	cmpInts(t, "tdl_verify.refresh_interval_seconds", 600, cfg.TDLVerify.RefreshIntervalSeconds)
	cmpInts(t, "tdl_verify.no_headers_lifetime_seconds", 7200, cfg.TDLVerify.NoHeadersLifetimeSeconds)
	cmpInts(t, "tdl_verify.max_list_bytes", 65536, cfg.TDLVerify.MaxListBytes)
	cmpInts(t, "tdl_verify.max_fetches_per_cycle", 500, cfg.TDLVerify.MaxFetchesPerCycle)
}

func TestTDLVerifyValidate(t *testing.T) {
	tests := []struct {
		name         string
		cfg          TDLVerify
		expectedErrs []string
	}{
		{
			name: "valid",
			cfg:  TDLVerify{Enabled: true, RefreshIntervalSeconds: 3600, NoHeadersLifetimeSeconds: 86400, MaxListBytes: 1, MaxFetchesPerCycle: 1},
		},
		{
			name: "disabled-skips-checks",
			cfg:  TDLVerify{Enabled: false},
		},
		{
			name:         "zero-refresh-interval",
			cfg:          TDLVerify{Enabled: true, RefreshIntervalSeconds: 0, NoHeadersLifetimeSeconds: 86400, MaxListBytes: 1, MaxFetchesPerCycle: 1},
			expectedErrs: []string{"tdl_verify.refresh_interval_seconds must be greater than 0. Got 0"},
		},
		{
			name:         "negative-lifetime",
			cfg:          TDLVerify{Enabled: true, RefreshIntervalSeconds: 3600, NoHeadersLifetimeSeconds: -1, MaxListBytes: 1, MaxFetchesPerCycle: 1},
			expectedErrs: []string{"tdl_verify.no_headers_lifetime_seconds must be greater than 0. Got -1"},
		},
		{
			name:         "zero-list-size-limit",
			cfg:          TDLVerify{Enabled: true, RefreshIntervalSeconds: 3600, NoHeadersLifetimeSeconds: 86400, MaxListBytes: 0, MaxFetchesPerCycle: 1},
			expectedErrs: []string{"tdl_verify.max_list_bytes must be greater than 0. Got 0"},
		},
		{
			name:         "negative-fetch-limit",
			cfg:          TDLVerify{Enabled: true, RefreshIntervalSeconds: 3600, NoHeadersLifetimeSeconds: 86400, MaxListBytes: 1, MaxFetchesPerCycle: -1},
			expectedErrs: []string{"tdl_verify.max_fetches_per_cycle must be greater than 0. Got -1"},
		},
		{
			name: "both-invalid",
			cfg:  TDLVerify{Enabled: true, RefreshIntervalSeconds: -5, NoHeadersLifetimeSeconds: 0, MaxListBytes: 1, MaxFetchesPerCycle: 1},
			expectedErrs: []string{
				"tdl_verify.refresh_interval_seconds must be greater than 0. Got -5",
				"tdl_verify.no_headers_lifetime_seconds must be greater than 0. Got 0",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs := tt.cfg.validate(nil)
			var messages []string
			for _, err := range errs {
				messages = append(messages, err.Error())
			}
			assert.Equal(t, tt.expectedErrs, messages)
		})
	}
}

func TestTDLVerifyValidatedWithConfiguration(t *testing.T) {
	cfg, v := newDefaultConfig(t)
	cfg.TDLVerify.RefreshIntervalSeconds = 0
	assertOneError(t, cfg.validate(v), "tdl_verify.refresh_interval_seconds must be greater than 0. Got 0")
}

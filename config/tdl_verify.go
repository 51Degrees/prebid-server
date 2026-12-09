package config

import (
	"fmt"

	"github.com/spf13/viper"
)

const (
	// defaultTDLVerifyRefreshIntervalSeconds is how often the reader of
	// TDL Verify lists runs a cycle by default.
	defaultTDLVerifyRefreshIntervalSeconds = 3600

	// defaultTDLVerifyNoHeadersLifetimeHours is how long a list is kept by
	// default when its response carries no caching headers, as TDL Verify's
	// reading rules allow.
	defaultTDLVerifyNoHeadersLifetimeHours = 24

	// defaultTDLVerifyMaxListBytes is the largest index or list the reader
	// accepts by default.
	defaultTDLVerifyMaxListBytes = 4 << 20

	// defaultTDLVerifyMaxFetchesPerCycle is how many indexes and lists one
	// cycle of the reader fetches at most by default.
	defaultTDLVerifyMaxFetchesPerCycle = 10000
)

// TDLVerify configures the background reader of TDL Verify lists, which
// decides which receivers are a pair with a publisher for a Terms Document
// Locator (TDL). Each fetch has a fixed limit of 10 seconds.
type TDLVerify struct {
	// Enabled starts the reader. With it off no list is read, so no
	// receiver is a pair with any publisher.
	Enabled bool `mapstructure:"enabled"`
	// RefreshIntervalSeconds is how often the reader runs a cycle. A cycle
	// fetches only the indexes and lists whose kept copies have expired.
	RefreshIntervalSeconds int `mapstructure:"refresh_interval_seconds"`
	// NoHeadersLifetimeSeconds is how long an index or list is kept when its
	// response carries no caching headers.
	NoHeadersLifetimeSeconds int `mapstructure:"no_headers_lifetime_seconds"`
	// MaxListBytes is the largest index or list the reader accepts. A larger
	// one is a failed fetch.
	MaxListBytes int `mapstructure:"max_list_bytes"`
	// MaxFetchesPerCycle is how many indexes and lists one cycle fetches at
	// most. A fetch over the limit is a failed fetch.
	MaxFetchesPerCycle int `mapstructure:"max_fetches_per_cycle"`
}

func (cfg *TDLVerify) validate(errs []error) []error {
	if !cfg.Enabled {
		return errs
	}
	if cfg.RefreshIntervalSeconds <= 0 {
		errs = append(errs, fmt.Errorf("tdl_verify.refresh_interval_seconds must be greater than 0. Got %d", cfg.RefreshIntervalSeconds))
	}
	if cfg.NoHeadersLifetimeSeconds <= 0 {
		errs = append(errs, fmt.Errorf("tdl_verify.no_headers_lifetime_seconds must be greater than 0. Got %d", cfg.NoHeadersLifetimeSeconds))
	}
	if cfg.MaxListBytes <= 0 {
		errs = append(errs, fmt.Errorf("tdl_verify.max_list_bytes must be greater than 0. Got %d", cfg.MaxListBytes))
	}
	if cfg.MaxFetchesPerCycle <= 0 {
		errs = append(errs, fmt.Errorf("tdl_verify.max_fetches_per_cycle must be greater than 0. Got %d", cfg.MaxFetchesPerCycle))
	}
	return errs
}

func setTDLVerifyDefaults(v *viper.Viper) {
	v.SetDefault("tdl_verify.enabled", true)
	v.SetDefault("tdl_verify.refresh_interval_seconds", defaultTDLVerifyRefreshIntervalSeconds)
	v.SetDefault("tdl_verify.no_headers_lifetime_seconds", defaultTDLVerifyNoHeadersLifetimeHours*60*60)
	v.SetDefault("tdl_verify.max_list_bytes", defaultTDLVerifyMaxListBytes)
	v.SetDefault("tdl_verify.max_fetches_per_cycle", defaultTDLVerifyMaxFetchesPerCycle)
}

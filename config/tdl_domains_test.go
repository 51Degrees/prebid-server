package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestModulesDomains(t *testing.T) {
	modules := Modules{
		"vendor": {
			"withdomain": map[string]interface{}{"enabled": true, "domain": "module.example"},
			"nodomain":   map[string]interface{}{"enabled": true},
			"notamap":    "value",
		},
	}
	assert.Equal(t, map[string]string{"vendor.withdomain": "module.example"}, modules.Domains())
	assert.Empty(t, modules.validateDomains(nil))

	modules["vendor"]["bad"] = map[string]interface{}{"domain": "https://module.example"}
	assert.Len(t, modules.validateDomains(nil), 1)
}

func TestAnalyticsDomains(t *testing.T) {
	analytics := Analytics{
		File:     FileLogs{Filename: "f"},
		Agma:     AgmaAnalytics{Domain: "agma.example"},
		Pubstack: Pubstack{Domain: "pubstack.example"},
	}
	assert.Equal(t, map[string]string{"agma": "agma.example", "pubstack": "pubstack.example"}, analytics.Domains())
	assert.Empty(t, analytics.validateDomains(nil))

	analytics.File.Domain = "Bad.Example"
	assert.Len(t, analytics.validateDomains(nil), 1)
}

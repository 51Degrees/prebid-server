package config

type Hooks struct {
	Enabled bool    `mapstructure:"enabled"`
	Modules Modules `mapstructure:"modules"`
	// HostExecutionPlan defined by the host company and is executed always
	HostExecutionPlan HookExecutionPlan `mapstructure:"host_execution_plan"`
	// DefaultAccountExecutionPlan can be replaced by the account-specific hook execution plan
	DefaultAccountExecutionPlan HookExecutionPlan `mapstructure:"default_account_execution_plan"`
}

// Modules mapping provides module specific configuration, format: map[vendor_name]map[module_name]interface{}
// actual configuration parsing performed by modules
type Modules map[string]map[string]interface{}

// moduleDomainKey is the key, in a module's configuration, of the primary
// organization domain of the party that receives the module's data, on
// which it publishes its TDL Verify lists. Core reads it, so a module needs
// no code of its own for it.
const moduleDomainKey = "domain"

// Domains returns the primary organization domain of each module that names
// one, keyed by the module's code in the format "vendor.module_name".
func (m Modules) Domains() map[string]string {
	domains := make(map[string]string)
	for vendor, modules := range m {
		for name, data := range modules {
			values, ok := data.(map[string]interface{})
			if !ok {
				continue
			}
			if domain, ok := values[moduleDomainKey].(string); ok && domain != "" {
				domains[vendor+"."+name] = domain
			}
		}
	}
	return domains
}

func (m Modules) validateDomains(errs []error) []error {
	for code, domain := range m.Domains() {
		if err := validateDomain(domain, "hooks.modules."+code); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

type HookExecutionPlan struct {
	Endpoints map[string]struct {
		Stages map[string]struct {
			Groups []HookExecutionGroup `mapstructure:"groups" json:"groups"`
		} `mapstructure:"stages" json:"stages"`
	} `mapstructure:"endpoints" json:"endpoints"`
}

type HookExecutionGroup struct {
	// Timeout specified in milliseconds.
	// Zero value marks the hook execution status with the "timeout" value.
	Timeout      int `mapstructure:"timeout" json:"timeout"`
	HookSequence []struct {
		// ModuleCode is a composite value in the format: {vendor_name}.{module_name}
		ModuleCode string `mapstructure:"module_code" json:"module_code"`
		// HookImplCode is an arbitrary value, used to identify hook when sending metrics, debug information, etc.
		HookImplCode string `mapstructure:"hook_impl_code" json:"hook_impl_code"`
	} `mapstructure:"hook_sequence" json:"hook_sequence"`
}

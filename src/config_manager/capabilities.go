package config_manager

// Explicit field capability values exposed by config schema consumers (CLI,
// ubus, CVM, admin UI). Empty/unknown values are never interpreted as public.
const (
	ReadTierPublic    = "public"
	ReadTierOwnerOnly = "owner_only"
	ReadTierWriteOnly = "write_only"

	RuntimeApplyLive    = "live"
	RuntimeApplyRestart = "restart"
)

// liveAppliedFields are the declared settings converged by
// ApplyOperatorSettings or the config-set live hook without a daemon restart.
var liveAppliedFields = map[string]bool{
	"private_ssid":                      true,
	"private_key":                       true,
	"private_encryption":                true,
	"admin_access":                      true,
	"upstream_wifi.vendor_ie_discovery": true,
}

// confirmationFields change money/connectivity risk enough that every write
// surface must require an explicit operator confirmation. They do not enable
// anything by themselves; validation and runtime gates still apply.
var confirmationFields = map[string]bool{
	"closing_mint_migration.auto_migrate": true,
	"mining.enabled":                      true,
	// radius.enabled opens a listener that grants sessions for redeemed
	// tokens — the same grant seam mining.enabled reaches — so it carries
	// the same explicit-confirmation requirement.
	"radius.enabled": true,
}

// annotateFieldCapabilities fills explicit, fail-closed capability metadata for
// every schema node. The defaults match the existing config_get contract:
// non-secrets are readable by any signed caller and secrets are write-only.
// A future restrictive field must still set owner_only explicitly.
func annotateFieldCapabilities(fields []FieldSchema, prefix string) []FieldSchema {
	for i := range fields {
		field := &fields[i]
		path := field.JSONKey
		if prefix != "" {
			path = prefix + "." + path
		}
		if field.Secret {
			field.ReadTier = ReadTierWriteOnly
		} else if field.ReadTier == "" {
			field.ReadTier = ReadTierPublic
		}
		if field.RuntimeApply == "" {
			if liveAppliedFields[path] {
				field.RuntimeApply = RuntimeApplyLive
			} else {
				field.RuntimeApply = RuntimeApplyRestart
			}
		}
		if confirmationFields[path] {
			field.ConfirmationRequired = true
		}
		if len(field.Children) > 0 {
			field.Children = annotateFieldCapabilities(field.Children, path)
		}
	}
	return fields
}

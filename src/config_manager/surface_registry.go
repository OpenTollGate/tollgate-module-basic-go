package config_manager

// Surface names used by the parity registry. They describe the canonical
// control surfaces, not deployment-specific UI implementations.
const (
	SurfaceConfigGet    = "config_get"
	SurfaceConfigSchema = "config_schema"
	SurfaceConfigSet    = "config_set"
	SurfaceConfigApply  = "config_apply"
	SurfaceAdminUI      = "admin_ui"
)

// ConfigSurfaceEntry is one field's explicit parity and capability row.
type ConfigSurfaceEntry struct {
	Path                 string   `json:"path"`
	ReadTier             string   `json:"read_tier"`
	Editable             bool     `json:"editable"`
	Secret               bool     `json:"secret"`
	ConfirmationRequired bool     `json:"confirmation_required"`
	Destructive          bool     `json:"destructive"`
	RuntimeApply         string   `json:"runtime_apply"`
	Surfaces             []string `json:"surfaces"`
}

// GetConfigSurfaceRegistry derives the canonical field-to-surface registry from
// GetConfigSchema. Every schema node is included so a UI field or CVM control
// cannot exist without a schema declaration, and every editable field carries
// both config_set and config_apply parity.
func GetConfigSurfaceRegistry() []ConfigSurfaceEntry {
	var out []ConfigSurfaceEntry
	var walk func(prefix string, fields []FieldSchema)
	walk = func(prefix string, fields []FieldSchema) {
		for _, field := range fields {
			path := field.JSONKey
			if prefix != "" {
				path = prefix + "." + path
			}
			surfaces := []string{SurfaceConfigGet, SurfaceConfigSchema, SurfaceAdminUI}
			if field.Editable {
				surfaces = append(surfaces, SurfaceConfigSet, SurfaceConfigApply)
			}
			out = append(out, ConfigSurfaceEntry{
				Path:                 path,
				ReadTier:             field.ReadTier,
				Editable:             field.Editable,
				Secret:               field.Secret,
				ConfirmationRequired: field.ConfirmationRequired,
				Destructive:          field.Destructive,
				RuntimeApply:         field.RuntimeApply,
				Surfaces:             surfaces,
			})
			walk(path, field.Children)
		}
	}
	walk("", GetConfigSchema())
	return out
}

// ValidateConfigSurfaceRegistry fails closed if any derived row has unknown
// capability metadata or mismatched surface parity.
func ValidateConfigSurfaceRegistry(entries []ConfigSurfaceEntry) error {
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if entry.Path == "" || seen[entry.Path] {
			return &SurfaceRegistryError{Path: entry.Path, Reason: "missing or duplicate path"}
		}
		seen[entry.Path] = true
		switch entry.ReadTier {
		case ReadTierPublic, ReadTierOwnerOnly, ReadTierWriteOnly:
		default:
			return &SurfaceRegistryError{Path: entry.Path, Reason: "unknown read_tier"}
		}
		switch entry.RuntimeApply {
		case RuntimeApplyLive, RuntimeApplyRestart:
		default:
			return &SurfaceRegistryError{Path: entry.Path, Reason: "unknown runtime_apply"}
		}
		if entry.Secret && entry.ReadTier != ReadTierWriteOnly {
			return &SurfaceRegistryError{Path: entry.Path, Reason: "secret is not write_only"}
		}
		if entry.Destructive && !entry.ConfirmationRequired {
			return &SurfaceRegistryError{Path: entry.Path, Reason: "destructive field lacks confirmation"}
		}
		if !containsSurface(entry.Surfaces, SurfaceConfigGet) ||
			!containsSurface(entry.Surfaces, SurfaceConfigSchema) ||
			!containsSurface(entry.Surfaces, SurfaceAdminUI) {
			return &SurfaceRegistryError{Path: entry.Path, Reason: "missing read/schema/UI surface"}
		}
		if entry.Editable && (!containsSurface(entry.Surfaces, SurfaceConfigSet) || !containsSurface(entry.Surfaces, SurfaceConfigApply)) {
			return &SurfaceRegistryError{Path: entry.Path, Reason: "editable field lacks write/apply surface"}
		}
		if !entry.Editable && containsSurface(entry.Surfaces, SurfaceConfigSet) {
			return &SurfaceRegistryError{Path: entry.Path, Reason: "non-editable field exposes config_set"}
		}
	}
	return nil
}

func containsSurface(surfaces []string, want string) bool {
	for _, surface := range surfaces {
		if surface == want {
			return true
		}
	}
	return false
}

type SurfaceRegistryError struct {
	Path   string
	Reason string
}

func (e *SurfaceRegistryError) Error() string {
	if e.Path == "" {
		return "config surface registry: " + e.Reason
	}
	return "config surface registry: " + e.Path + ": " + e.Reason
}

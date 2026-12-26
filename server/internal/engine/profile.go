package engine

import "strings"

// Profile describes a standardized compute engine size decoupled from
// application code. Environments choose which profiles are permitted and
// deployments / debug runs consume QuotaUnits from the workspace quota.
type Profile struct {
	ID             string `json:"id"`
	Label          string `json:"label"`
	Description    string `json:"description"`
	MemoryMB       int    `json:"memory_mb"`
	MaxSteps       int64  `json:"max_steps"`
	ExecTimeoutMS  int    `json:"exec_timeout_ms"`
	MaxOutputBytes int    `json:"max_output_bytes"`
	QuotaUnits     int    `json:"quota_units"`
}

var builtinProfiles = []Profile{
	{
		ID:             "xs",
		Label:          "XS · Micro",
		Description:    "Lightweight webhook validation, routing, and quick notebook checks.",
		MemoryMB:       64,
		MaxSteps:       500_000,
		ExecTimeoutMS:  15_000,
		MaxOutputBytes: 256 * 1024,
		QuotaUnits:     1,
	},
	{
		ID:             "s",
		Label:          "S · Standard",
		Description:    "Default compute size for interactive debugging and typical enterprise workflows.",
		MemoryMB:       128,
		MaxSteps:       2_000_000,
		ExecTimeoutMS:  30_000,
		MaxOutputBytes: 1024 * 1024,
		QuotaUnits:     2,
	},
	{
		ID:             "m",
		Label:          "M · Compute",
		Description:    "Multi-step LLM agent loops, report generation, and medium dataset transforms.",
		MemoryMB:       256,
		MaxSteps:       8_000_000,
		ExecTimeoutMS:  60_000,
		MaxOutputBytes: 4 * 1024 * 1024,
		QuotaUnits:     4,
	},
	{
		ID:             "l",
		Label:          "L · Performance",
		Description:    "High-throughput production pipelines and deep multi-tool orchestration.",
		MemoryMB:       512,
		MaxSteps:       25_000_000,
		ExecTimeoutMS:  120_000,
		MaxOutputBytes: 8 * 1024 * 1024,
		QuotaUnits:     8,
	},
	{
		ID:             "xl",
		Label:          "XL · Heavy",
		Description:    "Dedicated heavy compute tier for large batch analytics and long-running agents.",
		MemoryMB:       1024,
		MaxSteps:       100_000_000,
		ExecTimeoutMS:  300_000,
		MaxOutputBytes: 16 * 1024 * 1024,
		QuotaUnits:     16,
	},
}

// Profiles returns a copy of all standardized engine profiles in ascending order.
func Profiles() []Profile {
	out := make([]Profile, len(builtinProfiles))
	copy(out, builtinProfiles)
	return out
}

// LookupProfile returns the standardized engine profile for id (case-insensitive).
func LookupProfile(id string) (Profile, bool) {
	norm := strings.ToLower(strings.TrimSpace(id))
	for _, p := range builtinProfiles {
		if p.ID == norm {
			return p, true
		}
	}
	return Profile{}, false
}

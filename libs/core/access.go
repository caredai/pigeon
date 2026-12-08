package core

import "time"

// Role is a PostgreSQL role of a branch. Pigeon stores only its
// SCRAM-SHA-256 verifier; the proxy authenticates against it and
// compute_ctl writes it into pg_authid.
type Role struct {
	Name          string
	SCRAMVerifier string
	CreatedAt     time.Time
	// UpdatedAt changes when the password is reset.
	UpdatedAt time.Time
}

// Database is a database of a branch and the role that owns it.
type Database struct {
	Name      string
	Owner     string
	CreatedAt time.Time
}

// IPAllowRule is one entry of a project's IP allowlist: a single address,
// an a-b range, or a CIDR (pgident.ParseIPPattern). With
// ProtectedBranchesOnly the rule applies only to protected branches.
type IPAllowRule struct {
	Pattern               string
	ProtectedBranchesOnly bool
}

// AllowedIPs returns the patterns that apply to branch b. An empty result
// allows every address. When every rule is limited to protected branches
// and b is not protected, nothing applies.
func AllowedIPs(rules []IPAllowRule, b *Branch) []string {
	out := []string{}
	for _, r := range rules {
		if r.ProtectedBranchesOnly && !b.Protected {
			continue
		}
		out = append(out, r.Pattern)
	}
	return out
}

package placement

import (
	"errors"
	"fmt"
	"net"
	"strings"
)

// ErrAddrOutOfBoundary indicates a worker's advertised host:port falls outside
// the operator-configured pod/VPC/service DNS boundary or targets a forbidden
// link-local/metadata endpoint.
var ErrAddrOutOfBoundary = errors.New("placement: worker advertised address outside allowed boundary")

var (
	linkLocalV4 = mustCIDR("169.254.0.0/16")
	linkLocalV6 = mustCIDR("fe80::/10")
	awsMetaV6   = mustCIDR("fd00:ec2::254/128")
)

func mustCIDR(s string) *net.IPNet {
	_, n, err := net.ParseCIDR(s)
	if err != nil {
		panic(err)
	}
	return n
}

// AddrBoundary restricts which advertised host:port endpoints workers may
// register into serving_nodes. Link-local/cloud-metadata addresses are ALWAYS
// rejected. When AllowedCIDRs or AllowedDNSSuffixes are configured, every
// advertised address MUST match at least one configured CIDR or DNS suffix.
type AddrBoundary struct {
	AllowedCIDRs       []*net.IPNet
	AllowedDNSSuffixes []string
}

// Configured reports whether explicit operator allowlists are set.
func (b AddrBoundary) Configured() bool {
	return len(b.AllowedCIDRs) > 0 || len(b.AllowedDNSSuffixes) > 0
}

// Validate normalizes rawAddr and checks it against the boundary.
func (b AddrBoundary) Validate(rawAddr string) (string, error) {
	canonical, err := NormalizeNodeAddr(rawAddr)
	if err != nil {
		return "", err
	}
	host, _, err := net.SplitHostPort(canonical)
	if err != nil {
		return "", err
	}
	lowerHost := strings.ToLower(strings.TrimSuffix(host, "."))

	if ip := net.ParseIP(host); ip != nil {
		if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
			linkLocalV4.Contains(ip) || linkLocalV6.Contains(ip) || awsMetaV6.Contains(ip) {
			return "", fmt.Errorf("%w: forbidden link-local/metadata/multicast IP", ErrAddrOutOfBoundary)
		}
		if b.Configured() {
			for _, cidr := range b.AllowedCIDRs {
				if cidr != nil && cidr.Contains(ip) {
					return canonical, nil
				}
			}
			return "", fmt.Errorf("%w: IP outside configured worker CIDRs", ErrAddrOutOfBoundary)
		}
		return canonical, nil
	}

	// DNS hostname checks: always reject cloud metadata names.
	if lowerHost == "metadata.google.internal" || lowerHost == "metadata" || strings.HasSuffix(lowerHost, ".metadata.google.internal") {
		return "", fmt.Errorf("%w: forbidden metadata hostname", ErrAddrOutOfBoundary)
	}
	if b.Configured() {
		for _, suf := range b.AllowedDNSSuffixes {
			clean := strings.ToLower(strings.TrimPrefix(strings.TrimSuffix(strings.TrimSpace(suf), "."), "."))
			if clean == "" {
				continue
			}
			if lowerHost == clean || strings.HasSuffix(lowerHost, "."+clean) {
				return canonical, nil
			}
		}
		return "", fmt.Errorf("%w: hostname outside configured worker DNS suffixes", ErrAddrOutOfBoundary)
	}
	return canonical, nil
}

package device

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/device-management-toolkit/go-wsman-messages/v2/pkg/wsman/client"
)

// Allowlist restricts the actual address dialed, after DNS resolution, to the operator's AMT subnets.
type Allowlist []netip.Prefix

func ParseNetworks(value string) (Allowlist, error) {
	var result Allowlist
	for _, item := range strings.Split(value, ",") {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(item))
		if err != nil {
			return nil, errors.New("AMT_NETWORKS must contain comma-separated management CIDRs")
		}
		result = append(result, prefix.Masked())
	}
	return result, nil
}

func (a Allowlist) permits(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	for _, p := range a {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

var ErrDestination = errors.New("AMT destination is outside the configured management network")

func (a Allowlist) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return a.dialContext(ctx, network, address, client.TLSPort, client.RedirectionTLSPort)
}

func (a Allowlist) DialLegacyContext(ctx context.Context, network, address string) (net.Conn, error) {
	return a.dialContext(ctx, network, address, client.NonTLSPort, client.RedirectionNonTLSPort)
}

func (a Allowlist) dialContext(ctx context.Context, network, address, managementPort, consolePort string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || (port != managementPort && port != consolePort) || network != "tcp" {
		return nil, ErrDestination
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, ErrDestination
	}
	for _, ip := range ips {
		if !a.permits(ip) {
			return nil, ErrDestination
		}
	}
	d := net.Dialer{Timeout: 5 * time.Second}
	for _, ip := range ips {
		var conn net.Conn
		conn, err = d.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, err
}

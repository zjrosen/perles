package infrastructure

import (
	"fmt"
	"net/netip"
	"strings"
)

// validateDialTarget refuses a Dolt host or socket that is not a plain host
// name, IP literal or socket path, as bd does before it sends a credential
// (beads doltserver validateCredentialDialTarget, GH#7886). go-sql-driver's
// DSN grammar (user:pass@net(addr)/db) does not escape them, so a committed
// host such as "localhost#@tcp(evil.example" reads as this machine to a
// check and dials evil.example with the password. Perles connects through
// mysql.NewConnector, which never re-parses the address, but refuses these
// targets anyway: no real server is named that way.
//
// A host keeps to host-name and IP-literal characters, and one holding ':'
// or '%' must parse as an IP address; a socket path may not hold '@', '(' or
// ')'.
func validateDialTarget(beadsDir, host, socket string) error {
	if h := unbracketHost(host); h != "" {
		invalid := endpointError(beadsDir, fmt.Sprintf("dolt server host %q is not a host name or IP address, so perles did not connect", host))
		for _, r := range h {
			if !isDialHostRune(r) {
				return invalid
			}
		}
		if strings.ContainsAny(h, ":%") {
			if _, err := netip.ParseAddr(h); err != nil {
				return invalid
			}
		}
	}
	if strings.ContainsAny(socket, "@()") {
		return endpointError(beadsDir, fmt.Sprintf("dolt server socket %q contains a character ('@', '(' or ')') a connection address cannot carry, so perles did not connect", socket))
	}
	return nil
}

// isDialHostRune reports whether r may appear in a host name or IP literal
// (IPv6 zones included).
func isDialHostRune(r rune) bool {
	switch {
	case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		return true
	}
	return strings.ContainsRune(".-_:%", r)
}

// endpointError reports a Dolt server perles refuses to connect to.
func endpointError(beadsDir, detail string) error {
	return &UnsupportedWorkspaceError{Kind: WorkspaceUntrustedEndpoint, BeadsDir: beadsDir, Detail: detail}
}

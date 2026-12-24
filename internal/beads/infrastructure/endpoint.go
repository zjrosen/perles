package infrastructure

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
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

// trustedEndpointsFile is bd's pin store of the Dolt servers confirmed per
// workspace (beads internal/endpointtrust), under the user's config directory.
const trustedEndpointsFile = "trusted-endpoints.json"

// checkEndpointTrust withholds the Dolt password from a server the user has
// not confirmed, as bd >= 1.4.0 does (beads doltserver CheckEndpointTrust and
// endpointtrust.Check, #7887). The caller runs it only when there is a password
// to send.
//
// A socket must belong to the current user; with no TCP port to fall back to,
// that is all. The TCP endpoint is trusted when the host is a loopback address,
// when the user named it (BEADS_DOLT_SERVER_HOST in the shell, or, with no host
// in metadata.json, a dolt.host that does not come from the project), or when
// bd's pin for this workspace (trusted-endpoints.json, which bd records whenever
// a trusted endpoint is used) is the same endpoint. Anything else is named only
// by files a cloned repository supplies, and is refused: first use when nothing
// is pinned, a change when the pin differs. Perles only reads the pins.
func (w workspaceConfig) checkEndpointTrust(host string, port int, socket string) error {
	if socket != "" {
		if err := checkSocketOwner(w.beadsDir, socket); err != nil {
			return err
		}
	}
	if port <= 0 || classifyHost(host) != hostRemote || w.hostConfirmed() {
		return nil
	}
	origin := "mysql://" + net.JoinHostPort(strings.ToLower(unbracketHost(host)), strconv.Itoa(port))
	pinned, err := readEndpointPin(w.beadsDir)
	if err != nil {
		return endpointError(w.beadsDir, err.Error()+", so perles did not send the Dolt password")
	}
	switch pinned {
	case origin:
		return nil
	case "":
		return endpointError(w.beadsDir, fmt.Sprintf("dolt_server_host for this workspace is %s, which no private source has confirmed, so perles did not send the Dolt password", origin))
	default:
		return endpointError(w.beadsDir, fmt.Sprintf("dolt_server_host for this workspace changed from %s to %s, so perles did not send the Dolt password", pinned, origin))
	}
}

// hostConfirmed reports whether the user, not the project, named the Dolt
// host: BEADS_DOLT_SERVER_HOST in the shell (a .beads/.env cannot set it), or,
// when metadata.json names no host, a dolt.host from the shell or user config.
func (w workspaceConfig) hostConfirmed() bool {
	if h, fromDotenv := w.env.lookup("BEADS_DOLT_SERVER_HOST"); h != "" && !fromDotenv {
		return true
	}
	return w.meta.DoltServerHost == "" && !w.yaml.fromProject("dolt.host")
}

// readEndpointPin returns bd's pinned Dolt server origin for the workspace at
// beadsDir, or "" when there is none (no pin file, or no entry).
func readEndpointPin(beadsDir string) (string, error) {
	path, err := trustedEndpointsPath()
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(path) //nolint:gosec // bd's pin store in the user's config directory
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read trusted endpoints %s: %w", path, err)
	}
	var stored struct {
		Version    int                          `json:"version"`
		Workspaces map[string]map[string]string `json:"workspaces"`
	}
	if err := json.Unmarshal(data, &stored); err != nil {
		return "", fmt.Errorf("parse trusted endpoints %s: %w", path, err)
	}
	if stored.Version != 1 || stored.Workspaces == nil {
		return "", fmt.Errorf("invalid trusted endpoints file %s", path)
	}
	return stored.Workspaces[endpointWorkspaceKey(beadsDir)]["dolt-server"], nil
}

// trustedEndpointsPath is bd's pin store: %APPDATA%\beads on Windows, else
// $XDG_CONFIG_HOME/beads, else ~/.config/beads. Relative values are skipped.
func trustedEndpointsPath() (string, error) {
	absEnv := func(key string) string {
		v := strings.TrimSpace(os.Getenv(key))
		if v == "" || !filepath.IsAbs(v) {
			return ""
		}
		return filepath.Clean(v)
	}
	if runtime.GOOS == "windows" {
		if appdata := absEnv("APPDATA"); appdata != "" {
			return filepath.Join(appdata, "beads", trustedEndpointsFile), nil
		}
	}
	if xdg := absEnv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "beads", trustedEndpointsFile), nil
	}
	if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
		return filepath.Join(filepath.Clean(home), ".config", "beads", trustedEndpointsFile), nil
	}
	return "", errors.New("find user config directory: no HOME, XDG_CONFIG_HOME or APPDATA")
}

// endpointWorkspaceKey is bd's pin key for a workspace: the absolute .beads
// path with symlinks resolved (endpointtrust cleanWorkspaceKey).
func endpointWorkspaceKey(beadsDir string) string {
	abs, err := filepath.Abs(beadsDir)
	if err != nil {
		return filepath.Clean(beadsDir)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	return filepath.Clean(abs)
}

// checkSocketOwner refuses a unix socket another user owns
// (endpointtrust checkUnixSocketOwnership). A missing socket, or a platform
// without user ids, passes.
func checkSocketOwner(beadsDir, socket string) error {
	euid := os.Geteuid()
	if euid < 0 {
		return nil
	}
	info, err := os.Lstat(socket)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return endpointError(beadsDir, fmt.Sprintf("stat unix socket %q: %v, so perles did not send the Dolt password", socket, err))
	}
	sys := reflect.ValueOf(info.Sys())
	if sys.Kind() != reflect.Pointer || sys.IsNil() {
		return nil
	}
	if uid := sys.Elem().FieldByName("Uid"); uid.IsValid() && uid.CanUint() && uid.Uint() != uint64(euid) {
		return endpointError(beadsDir, fmt.Sprintf("unix socket %q is owned by uid %d, not current uid %d, so perles did not send the Dolt password", socket, uid.Uint(), euid))
	}
	return nil
}

package codex

import (
	"strings"
	"testing"

	toml "github.com/pelletier/go-toml/v2"
	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/client"
)

func TestFormatMCPServers_EmptyMeansNoMCPFlag(t *testing.T) {
	cfg, err := configFromClient(client.Config{Prompt: "p", SessionID: "s"})
	require.NoError(t, err)
	require.Nil(t, cfg.MCPConfig)
	require.NotContains(t, buildArgs(cfg, false), "-c")
	require.NotContains(t, buildArgs(cfg, true), "-c")
}

func TestFormatMCPServers_OneFlagPerServerWithHeaders(t *testing.T) {
	cfg, err := configFromClient(client.Config{MCPServers: []client.MCPServer{
		{Name: "a", URL: "http://localhost:1/a"},
		{Name: "b", URL: "http://localhost:1/b", Headers: map[string]string{"Y": "2", "X": "1"}},
	}})
	require.NoError(t, err)
	require.Equal(t, []string{
		`mcp_servers.a={url="http://localhost:1/a"}`,
		`mcp_servers.b={url="http://localhost:1/b",http_headers={"X"="1","Y"="2"}}`,
	}, cfg.MCPConfig)
	require.Equal(t, []string{"exec", "--json", "-m", "gpt-6-sol", "-c", cfg.MCPConfig[0], "-c", cfg.MCPConfig[1]}, buildArgs(cfg, false))
}

// mcpOverride is the value side of a codex -c mcp_servers.NAME=VALUE override.
type mcpOverride struct {
	URL         string            `toml:"url"`
	HTTPHeaders map[string]string `toml:"http_headers"`
}

// parseOverride parses a -c argument the way codex does: the key is everything before
// the first '=' split on '.', and the value is parsed as a TOML value.
func parseOverride(t *testing.T, arg string) ([]string, mcpOverride) {
	t.Helper()
	key, value, ok := strings.Cut(arg, "=")
	require.True(t, ok, "no '=' in %q", arg)
	var doc struct {
		V mcpOverride `toml:"v"`
	}
	require.NoError(t, toml.Unmarshal([]byte("v = "+value), &doc), "value %q is not valid TOML", value)
	return strings.Split(key, "."), doc.V
}

func TestFormatMCPServers_EscapesValuesAsTOML(t *testing.T) {
	tests := []struct {
		name    string
		url     string
		headers map[string]string
		want    string
	}{
		{name: "quotes", url: `http://h/w/"q"`, want: `mcp_servers.s={url="http://h/w/\"q\""}`},
		{name: "backslash", url: `http://h/a\b\"c`, want: `mcp_servers.s={url="http://h/a\\b\\\"c"}`},
		{name: "newline and tab", url: "http://h/a\nb\tc\r", want: `mcp_servers.s={url="http://h/a\nb\tc\r"}`},
		{name: "other control chars", url: "a\x00b\x1fc\x7f\b\f", want: `mcp_servers.s={url="a\u0000b\u001Fc\u007F\b\f"}`},
		{name: "unicode kept literal", url: "http://h/ü/日本/😀", want: `mcp_servers.s={url="http://h/ü/日本/😀"}`},
		{name: "toml injection", url: `x"},evil={url="y`, want: `mcp_servers.s={url="x\"},evil={url=\"y"}`},
		{
			name:    "headers",
			url:     "http://h/",
			headers: map[string]string{`Auth "x"`: "Bearer a\\b\n", "k.with=dots": `v"},z={`},
			want:    `mcp_servers.s={url="http://h/",http_headers={"Auth \"x\""="Bearer a\\b\n","k.with=dots"="v\"},z={"}}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := formatMCPServers([]client.MCPServer{{Name: "s", URL: tt.url, Headers: tt.headers}})
			require.NoError(t, err)
			require.Equal(t, []string{tt.want}, got)

			path, v := parseOverride(t, got[0])
			require.Equal(t, []string{"mcp_servers", "s"}, path)
			require.Equal(t, tt.url, v.URL)
			if tt.headers == nil {
				require.Nil(t, v.HTTPHeaders)
			} else {
				require.Equal(t, tt.headers, v.HTTPHeaders)
			}
		})
	}
}

func TestFormatMCPServers_InvalidUTF8BecomesReplacementChar(t *testing.T) {
	got, err := formatMCPServers([]client.MCPServer{{Name: "s", URL: "a\xffb"}})
	require.NoError(t, err)
	_, v := parseOverride(t, got[0])
	require.Equal(t, "a�b", v.URL)
}

func TestFormatMCPServers_RejectsNameThatIsNotABareKey(t *testing.T) {
	for _, name := range []string{"", "a.b", "a=b", `a"b`, "a b", "ü", "a\nb"} {
		t.Run(name, func(t *testing.T) {
			got, err := formatMCPServers([]client.MCPServer{{Name: name, URL: "http://h/"}})
			require.ErrorContains(t, err, "codex MCP server name")
			require.Nil(t, got)

			_, err = configFromClient(client.Config{MCPServers: []client.MCPServer{{Name: name, URL: "http://h/"}}})
			require.Error(t, err)
		})
	}
}

func TestFormatMCPServers_PerlesServerNamesAreBareKeys(t *testing.T) {
	for _, name := range []string{client.CoordinatorServerName, client.WorkerServerName, client.ObserverServerName} {
		got, err := formatMCPServers([]client.MCPServer{{Name: name, URL: "http://h/"}})
		require.NoError(t, err)
		path, _ := parseOverride(t, got[0])
		require.Equal(t, []string{"mcp_servers", name}, path)
	}
}

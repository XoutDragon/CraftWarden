package paneltest

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"craftwarden/internal/fakes"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type bearerTransport string

func (t bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(t))
	return http.DefaultTransport.RoundTrip(r)
}

// Agent connects the official MCP client to the panel with a token.
func Agent(t *testing.T, url, token string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint: url + "/mcp", HTTPClient: &http.Client{Transport: bearerTransport(token)},
		DisableStandaloneSSE: true, MaxRetries: -1,
	}, nil)
	fakes.Must(t, err)
	t.Cleanup(func() { session.Close() })
	return session
}

// CallTool runs a tool and returns its text, and whether it was refused or failed.
func CallTool(s *mcp.ClientSession, name string, args map[string]any) (string, bool) {
	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return err.Error(), true
	}
	var text strings.Builder
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			text.WriteString(t.Text)
		}
	}
	return text.String(), res.IsError
}

// ToolNames are the tools an agent is offered.
func ToolNames(t *testing.T, s *mcp.ClientSession) []string {
	t.Helper()
	res, err := s.ListTools(context.Background(), nil)
	fakes.Must(t, err)
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

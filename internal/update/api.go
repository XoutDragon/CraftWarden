package update

import (
	"fmt"
	"net/http"

	"craftwarden/internal/auth"
	"craftwarden/internal/content"
	"craftwarden/internal/server"
	"craftwarden/internal/webapi"
)

const supplyRoute = "POST /api/servers/{id}/updates/files"

func Routes(a *webapi.API, updates *Updates) {
	updates.ForServer(a, "GET /api/servers/{id}/updates", auth.PermContent, func(s *server.Server, c *webapi.Call) (any, error) {
		c.LongAnswer()
		return updates.Of(s).UpdateOptions(c.R.Context())
	})
	updates.ForServer(a, "POST /api/servers/{id}/updates/check", auth.PermContent, func(s *server.Server, c *webapi.Call) (any, error) {
		var in struct {
			Version       string `json:"version"`
			PackVersionID string `json:"packVersionId"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.Detail = in.Version + " " + in.PackVersionID
		c.LongAnswer()
		if in.Version == "" && in.PackVersionID == "" {
			return updates.Of(s).FindUpdate(c.R.Context())
		}
		return updates.Of(s).CheckUpdate(c.R.Context(), in.Version, in.PackVersionID)
	})
	updates.ForServer(a, "POST /api/servers/{id}/updates", auth.PermContent, func(s *server.Server, c *webapi.Call) (any, error) {
		var in struct {
			CheckID string   `json:"checkId"`
			Disable []string `json:"disable"`
			Keep    []string `json:"keep"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.Detail = fmt.Sprintf("turn off %q, keep %q", in.Disable, in.Keep)
		c.LongAnswer()
		return nil, updates.Of(s).StartUpdate(in.CheckID, in.Disable, in.Keep)
	})
	// Only a file CurseForge lists for the pack is taken, so it is no more than
	// starting the update allows.
	updates.ForServer(a, a.Large(supplyRoute), auth.PermContent, func(s *server.Server, c *webapi.Call) (any, error) {
		c.LongUpload()
		c.Detail = c.R.URL.Query().Get("name")
		blocked, err := updates.Of(s).SupplyFile(c.R.URL.Query().Get("checkId"), http.MaxBytesReader(c.W, c.R.Body, content.MaxUpload+1))
		return map[string]any{"blocked": blocked}, err
	})
	updates.ForServer(a, "GET /api/servers/{id}/bedrock-update", auth.PermManage, func(s *server.Server, c *webapi.Call) (any, error) {
		return updates.Of(s).BedrockUpdate(c.R.Context())
	})
	updates.ForServer(a, "POST /api/servers/{id}/bedrock-update", auth.PermManage, func(s *server.Server, _ *webapi.Call) (any, error) {
		return nil, updates.Of(s).StartBedrockUpdate()
	})
}

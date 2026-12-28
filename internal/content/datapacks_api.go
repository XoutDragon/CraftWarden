package content

import (
	"fmt"
	"net/http"
	"strconv"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/server"
	"craftwarden/internal/webapi"
)

const datapackUploadRoute = "POST /api/servers/{id}/datapacks/upload"

func datapackRoutes(a *webapi.API, mods *Mods) {
	mods.ForServer(a, "GET /api/servers/{id}/datapacks", auth.PermView, func(s *server.Server, c *webapi.Call) (any, error) {
		return mods.Of(s).Datapacks(c.R.Context())
	})
	mods.ForServer(a, "PATCH /api/servers/{id}/datapacks/{name}", auth.PermContent, func(s *server.Server, c *webapi.Call) (any, error) {
		var in struct {
			Enabled *bool `json:"enabled"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		if in.Enabled == nil {
			return nil, apierr.Invalid("say whether it should be on or off")
		}
		name := c.R.PathValue("name")
		c.Detail = fmt.Sprintf("%s enabled=%v", name, *in.Enabled)
		return nil, mods.Of(s).SetDatapack(name, *in.Enabled)
	})
	mods.ForServer(a, "DELETE /api/servers/{id}/datapacks/{name}", auth.PermContent, func(s *server.Server, c *webapi.Call) (any, error) {
		enabled, err := strconv.ParseBool(c.R.URL.Query().Get("enabled"))
		if err != nil {
			return nil, apierr.Invalid("say whether it is on or off, with enabled=true or enabled=false")
		}
		c.Detail = c.R.PathValue("name")
		return nil, mods.Of(s).RemoveDatapack(c.Detail, enabled)
	})
	mods.ForServer(a, "GET /api/servers/{id}/datapacks/search", auth.PermContent, func(s *server.Server, c *webapi.Call) (any, error) {
		offset, err := offsetOf(c)
		if err != nil {
			return nil, err
		}
		return mods.Of(s).SearchDatapacks(c.R.Context(), c.R.URL.Query().Get("q"), offset)
	})
	type choice struct {
		ProjectID string `json:"projectId"`
		VersionID string `json:"versionId"`
	}
	mods.ForServer(a, "POST /api/servers/{id}/datapacks/plan", auth.PermContent, func(s *server.Server, c *webapi.Call) (any, error) {
		var in choice
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.Detail = in.ProjectID
		c.LongAnswer()
		return mods.Of(s).PlanDatapack(c.R.Context(), in.ProjectID, in.VersionID)
	})
	mods.ForServer(a, "POST /api/servers/{id}/datapacks", auth.PermContent, func(s *server.Server, c *webapi.Call) (any, error) {
		var in choice
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		if in.VersionID == "" {
			return nil, apierr.Invalid("ask for a plan first, and send its version id")
		}
		c.LongAnswer()
		plan, err := mods.Of(s).AddDatapack(c.R.Context(), in.ProjectID, in.VersionID)
		if err == nil {
			c.Detail = plan.File + " " + plan.Version + " sha512 " + plan.download.Hashes.SHA512
		}
		return nil, err
	})
	// Managing only, as for a .jar: a pack's functions run commands.
	mods.ForServer(a, a.Large(datapackUploadRoute), auth.PermManage, func(s *server.Server, c *webapi.Call) (any, error) {
		c.LongUpload()
		name := c.R.URL.Query().Get("name")
		sum, err := mods.Of(s).UploadDatapack(name, http.MaxBytesReader(c.W, c.R.Body, MaxUpload+1))
		if err == nil {
			c.Detail = name + " sha512 " + sum
		}
		return nil, err
	})
}

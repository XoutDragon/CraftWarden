package content

import (
	"fmt"
	"net/http"
	"strconv"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/catalog"
	"craftwarden/internal/server"
	"craftwarden/internal/webapi"
)

// The upload reads its own body: it is far larger than any other request.
const uploadRoute = "POST /api/servers/{id}/content/upload"

// offsetOf is where a page of search results starts.
func offsetOf(c *webapi.Call) (int, error) {
	v := c.R.URL.Query().Get("offset")
	if v == "" {
		return 0, nil
	}
	offset, err := strconv.Atoi(v)
	if err != nil {
		return 0, apierr.Invalid("offset has to be a number")
	}
	return offset, nil
}

func Routes(a *webapi.API, mods *Mods) {
	datapackRoutes(a, mods)
	mods.ForServer(a, "GET /api/servers/{id}/content", auth.PermView, func(s *server.Server, c *webapi.Call) (any, error) {
		return mods.Of(s).Content(c.R.Context())
	})
	mods.ForServer(a, "GET /api/servers/{id}/content/search", auth.PermContent, func(s *server.Server, c *webapi.Call) (any, error) {
		q := c.R.URL.Query()
		offset, err := offsetOf(c)
		if err != nil {
			return nil, err
		}
		return mods.Of(s).Search(c.R.Context(), q.Get("source"), q.Get("q"), offset)
	})
	mods.ForServer(a, "GET /api/servers/{id}/content/updates", auth.PermContent, func(s *server.Server, c *webapi.Call) (any, error) {
		return mods.Of(s).Updates(c.R.Context())
	})

	type choice struct {
		ProjectID string `json:"projectId"`
		VersionID string `json:"versionId"`
		Source    string `json:"source"`
	}
	mods.ForServer(a, "POST /api/servers/{id}/content/plan", auth.PermContent, func(s *server.Server, c *webapi.Call) (any, error) {
		var in choice
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.Detail = in.ProjectID
		c.LongAnswer()
		return mods.Of(s).Plan(c.R.Context(), in.Source, in.ProjectID, in.VersionID)
	})
	mods.ForServer(a, "POST /api/servers/{id}/content", auth.PermContent, func(s *server.Server, c *webapi.Call) (any, error) {
		var in struct {
			choice
			Shown []string `json:"shown"` // version ids from the plan
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		if len(in.Shown) == 0 {
			return nil, apierr.Invalid("ask for a plan first, and send its version ids as shown")
		}
		c.LongAnswer()
		plan, err := mods.Of(s).AddContent(c.R.Context(), in.Source, in.ProjectID, in.VersionID, in.Shown)
		for _, item := range plan.Items {
			c.Detail += fmt.Sprintf("%s %s; ", item.File, item.Version)
		}
		return nil, err
	})
	mods.ForServer(a, "PATCH /api/servers/{id}/content/{file}", auth.PermContent, func(s *server.Server, c *webapi.Call) (any, error) {
		var in struct {
			Enabled *bool `json:"enabled"`
			Force   bool  `json:"force"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		if in.Enabled == nil {
			return nil, apierr.Invalid("say whether it should be on or off")
		}
		file := c.R.PathValue("file")
		c.Detail = fmt.Sprintf("%s enabled=%v", file, *in.Enabled)
		return nil, mods.Of(s).SetEnabled(c.R.Context(), file, *in.Enabled, in.Force)
	})
	mods.ForServer(a, "DELETE /api/servers/{id}/content/{file}", auth.PermContent, func(s *server.Server, c *webapi.Call) (any, error) {
		c.Detail = c.R.PathValue("file")
		return nil, mods.Of(s).Remove(c.R.Context(), c.Detail, c.R.URL.Query().Get("force") == "true")
	})
	a.Handle("GET /api/geyser/versions", auth.PermManage, func(c *webapi.Call) (any, error) {
		return mods.GeyserVersions(c.R.Context())
	})
	mods.ForServer(a, "GET /api/servers/{id}/geyser", auth.PermContent, func(s *server.Server, c *webapi.Call) (any, error) {
		return mods.Of(s).Geyser(c.R.Context())
	})
	mods.ForServer(a, "PUT /api/servers/{id}/geyser", auth.PermContent, func(s *server.Server, c *webapi.Call) (any, error) {
		var in struct {
			Enabled *bool `json:"enabled"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		if in.Enabled == nil {
			return nil, apierr.Invalid("say whether it should be on or off")
		}
		c.Detail = fmt.Sprintf("enabled=%v", *in.Enabled)
		c.LongAnswer()
		if err := mods.Of(s).SetGeyser(c.R.Context(), *in.Enabled); err != nil {
			return nil, err
		}
		return mods.Of(s).Geyser(c.R.Context())
	})
	// Managing only: an uploaded file is any program the user likes.
	mods.ForServer(a, a.Large(uploadRoute), auth.PermManage, func(s *server.Server, c *webapi.Call) (any, error) {
		c.LongUpload()
		q := c.R.URL.Query()
		body := http.MaxBytesReader(c.W, c.R.Body, MaxUpload+1)
		name := q.Get("name")
		var sum string
		var err error
		if q.Get("source") == catalog.SourceCurseForge {
			// A file CurseForge would not send, fetched by the user.
			name = "curseforge " + q.Get("projectId") + " " + q.Get("versionId")
			sum, err = mods.Of(s).UploadBlocked(c.R.Context(), q.Get("projectId"), q.Get("versionId"), body)
		} else {
			sum, err = mods.Of(s).Upload(name, body)
		}
		if err == nil {
			c.Detail = name + " sha512 " + sum
		}
		return nil, err
	})
}

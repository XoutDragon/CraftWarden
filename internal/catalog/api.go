package catalog

import (
	"craftwarden/internal/auth"
	"craftwarden/internal/webapi"
)

// The user's CurseForge key. It is written, never read back.

func Routes(a *webapi.API, curse *CurseForge) {
	state := func() map[string]bool { return map[string]bool{"keySet": curse.KeySet()} }
	a.Handle("GET /api/curseforge", auth.PermManage, func(*webapi.Call) (any, error) { return state(), nil })
	a.Handle("PUT /api/curseforge", auth.PermManage, func(c *webapi.Call) (any, error) {
		var in struct {
			Key string `json:"key"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		if err := curse.SetKey(c.R.Context(), in.Key); err != nil {
			return nil, err
		}
		return state(), nil
	})
	a.Handle("DELETE /api/curseforge", auth.PermManage, func(*webapi.Call) (any, error) {
		if err := curse.RemoveKey(); err != nil {
			return nil, err
		}
		return state(), nil
	})
}

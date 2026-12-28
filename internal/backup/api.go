package backup

import (
	"fmt"
	"net/http"
	"os"
	"strings"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"
	"craftwarden/internal/server"
	"craftwarden/internal/webapi"
)

func Routes(a *webapi.API, backups *Backups) {
	backups.ForServer(a, "GET /api/servers/{id}/backups", auth.PermView, func(s *server.Server, _ *webapi.Call) (any, error) {
		return backups.Of(s).Backups()
	})
	backups.ForServer(a, "POST /api/servers/{id}/backups", auth.PermBackup, func(s *server.Server, _ *webapi.Call) (any, error) {
		return nil, backups.Of(s).StartBackup(ReasonManual)
	})
	backups.ForServer(a, "POST /api/servers/{id}/backups/{backup}/restore", auth.PermRestore, func(s *server.Server, c *webapi.Call) (any, error) {
		q := c.R.URL.Query()
		from := RestoreSource{Destination: q.Get("destination"), Panel: q.Get("panel"), Server: q.Get("server"),
			Confirm: q.Get("confirm") == "true"}
		// Naming another panel or server reaches backups that are not this
		// server's own.
		if (from.Panel != "" || from.Server != "") && !c.User.Can(auth.PermManage) {
			return nil, apierr.New(403, "only an admin can restore another server's backup")
		}
		c.Detail = strings.TrimSpace(c.R.PathValue("backup") + " " + from.Destination + " " + from.Panel + " " + from.Server)
		return nil, backups.Of(s).RestoreFrom(c.R.PathValue("backup"), from)
	})
	backups.ForServer(a, "DELETE /api/servers/{id}/restore", auth.PermRestore, func(s *server.Server, _ *webapi.Call) (any, error) {
		return nil, backups.Of(s).CancelRestore()
	})
	backups.ForServer(a, "DELETE /api/servers/{id}/backups/{backup}", auth.PermRestore, func(s *server.Server, c *webapi.Call) (any, error) {
		from := c.R.URL.Query().Get("destination")
		c.Detail = strings.TrimSpace(c.R.PathValue("backup") + " " + from)
		return nil, backups.Of(s).DeleteBackup(c.R.PathValue("backup"), from)
	})
	backups.ForServer(a, "GET /api/servers/{id}/backup-plans", auth.PermView, func(s *server.Server, _ *webapi.Call) (any, error) {
		return backups.Of(s).Plans()
	})
	backups.ForServer(a, "POST /api/servers/{id}/backup-plans", auth.PermRestore, func(s *server.Server, c *webapi.Call) (any, error) {
		var in PlanInput
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		id, err := backups.Of(s).AddPlan(in)
		if err != nil {
			return nil, err
		}
		c.Detail = planDetail(id, in)
		return map[string]string{"id": id}, nil
	})
	backups.ForServer(a, "PUT /api/servers/{id}/backup-plans/{plan}", auth.PermRestore, func(s *server.Server, c *webapi.Call) (any, error) {
		var in PlanInput
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.Detail = planDetail(c.R.PathValue("plan"), in)
		return nil, backups.Of(s).ChangePlan(c.R.PathValue("plan"), in)
	})
	backups.ForServer(a, "DELETE /api/servers/{id}/backup-plans/{plan}", auth.PermRestore, func(s *server.Server, c *webapi.Call) (any, error) {
		with := c.R.URL.Query().Get("backups") == "delete"
		c.Detail = c.R.PathValue("plan")
		if with {
			c.Detail += " and its backups"
		}
		return nil, backups.Of(s).DeletePlan(c.R.PathValue("plan"), with)
	})
	backups.ForServer(a, "POST /api/servers/{id}/backup-plans/{plan}/run", auth.PermBackup, func(s *server.Server, c *webapi.Call) (any, error) {
		c.Detail = c.R.PathValue("plan")
		return nil, backups.Of(s).RunPlan(c.Detail)
	})
	destinationRoutes(a, backups)
	backups.ForServer(a, "GET /api/servers/{id}/backup-schedule", auth.PermRestore, func(s *server.Server, _ *webapi.Call) (any, error) {
		return backups.Of(s).Schedule(), nil
	})
	backups.ForServer(a, "PUT /api/servers/{id}/backup-schedule", auth.PermRestore, func(s *server.Server, c *webapi.Call) (any, error) {
		var in Schedule
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.Detail = fmt.Sprintf("every %d hours, keep %d", in.EveryHours, in.Keep)
		return nil, backups.Of(s).SetSchedule(in)
	})
	a.Route("GET /api/servers/{id}/backups/{backup}/file", auth.PermRestore, func(c *webapi.Call) { serveBackup(a, backups, c) })
}

func planDetail(id string, in PlanInput) string {
	return fmt.Sprintf("%s: %s, every %d hours, keep %d, to %s", id, in.Name, in.EveryHours, in.Keep, in.Destination)
}

func destinationRoutes(a *webapi.API, backups *Backups) {
	a.Handle("GET /api/backup-destinations", auth.PermManage, func(*webapi.Call) (any, error) {
		list, _, err := backups.Destinations()
		return list, err
	})
	save := func(c *webapi.Call, id string) (any, error) {
		var in Destination
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		in.ID, in.Marker = id, ""
		out, err := backups.SaveDestination(in)
		if err != nil {
			return nil, err
		}
		where := out.Path
		if out.Type == destSSH {
			where = fmt.Sprintf("%s@%s:%d %s", out.User, out.Host, out.Port, out.Path)
		}
		c.Detail = fmt.Sprintf("%s: %s, %s", out.ID, out.Name, where)
		return out, nil
	}
	a.Handle("GET /api/backup-ssh/key", auth.PermManage, func(*webapi.Call) (any, error) {
		key, err := backups.PublicKey()
		return map[string]string{"publicKey": key}, err
	})
	a.Handle("POST /api/backup-ssh/host-key", auth.PermManage, func(c *webapi.Call) (any, error) {
		var in struct {
			Host string `json:"host"`
			Port int    `json:"port"`
		}
		if err := webapi.ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		if in.Port == 0 {
			in.Port = 22
		}
		c.Detail = fmt.Sprintf("%s:%d", in.Host, in.Port)
		return backups.ScanHostKey(strings.Trim(in.Host, " []"), in.Port)
	})
	a.Handle("POST /api/backup-destinations", auth.PermManage, func(c *webapi.Call) (any, error) { return save(c, "") })
	a.Handle("PUT /api/backup-destinations/{destination}", auth.PermManage, func(c *webapi.Call) (any, error) {
		id := c.R.PathValue("destination")
		if id == "" {
			return nil, apierr.New(404, "backup destination not found")
		}
		return save(c, id)
	})
	a.Handle("DELETE /api/backup-destinations/{destination}", auth.PermManage, func(c *webapi.Call) (any, error) {
		c.Detail = c.R.PathValue("destination")
		return nil, backups.DeleteDestination(c.Detail)
	})
	a.Handle("POST /api/backup-destinations/{destination}/test", auth.PermManage, func(c *webapi.Call) (any, error) {
		c.Detail = c.R.PathValue("destination")
		return nil, backups.TestDestination(c.Detail)
	})
	a.Handle("GET /api/backup-destinations/{destination}/backups", auth.PermManage, func(c *webapi.Call) (any, error) {
		return backups.OtherBackups(c.R.PathValue("destination"))
	})
}

// serveBackup sends a backup's zip. It holds the whole server, passwords in
// server.properties included, so who took a copy is recorded.
func serveBackup(a *webapi.API, backups *Backups, c *webapi.Call) {
	id := c.R.PathValue("id")
	s := backups.Get(id)
	if s == nil || !c.User.Allows(id) {
		webapi.WriteResult(c.W, nil, apierr.New(404, "server not found"))
		return
	}
	meta, err := backups.Of(s).backup(c.R.PathValue("backup"))
	var f *os.File
	if err == nil {
		f, err = os.Open(backups.Of(s).backupPath(meta.ID, ".zip"))
	}
	if err != nil {
		if webapi.IsFileError(err) {
			err = apierr.New(500, "the backup could not be read")
		}
		webapi.WriteResult(c.W, nil, err)
		return
	}
	defer f.Close()
	if c.R.Method == http.MethodGet {
		if err := a.NoteRead(c, "GET /api/servers/{id}/backups/{backup}/file", id, meta.ID); err != nil {
			webapi.WriteResult(c.W, nil, err)
			return
		}
	}
	c.W.Header().Set("Content-Type", "application/zip")
	c.W.Header().Set("Content-Disposition",
		fmt.Sprintf(`attachment; filename="craftwarden-%s-%s.zip"`, id, meta.ID))
	http.ServeContent(a.Steady(c.W), c.R, "", meta.Created, f)
}

package webapi

import (
	"errors"
	"fmt"
	"strings"

	"craftwarden/internal/apierr"
	"craftwarden/internal/auth"

	"rsc.io/qr"
)

// accountRoutes adds setup, sign-in and account management.
func (a *API) accountRoutes() {
	type sessionView struct {
		Name        string            `json:"name"`
		Role        string            `json:"role"`
		Permissions []auth.Permission `json:"permissions"`
		// Servers is what custom roles add, server by server.
		Servers map[string][]auth.Permission `json:"servers"`
		Manages bool                         `json:"manages"` // the members of some role
		TwoStep bool                         `json:"twoStep"` // signs in with a code too
		// NeedsTwoStep names roles that give nothing until it does.
		NeedsTwoStep []string          `json:"needsTwoStep"`
		Links        map[string]string `json:"links"` // who it is at each provider
	}
	a.Handle("GET /api/session", auth.PermPublic, func(c *Call) (any, error) {
		var out struct {
			SetupNeeded bool         `json:"setupNeeded"`
			User        *sessionView `json:"user"`
		}
		out.SetupNeeded = !a.Auth.HasAccounts()
		if p, ok := a.Auth.Lookup(c.token()); ok {
			for _, u := range a.Auth.Users() {
				if u.Name == p.Name {
					out.User = &sessionView{u.Name, u.Role, p.Permissions, p.Grants, a.Auth.Manages(u.Name), u.TwoStep, a.Auth.NeedsTwoStep(u.Name), a.Auth.LinkedAs(u.Name)}
					if out.User.Servers == nil {
						out.User.Servers = map[string][]auth.Permission{}
					}
				}
			}
		}
		return out, nil
	})

	a.Handle("POST /api/setup", auth.PermPublic, func(c *Call) (any, error) {
		var in struct {
			Code     string `json:"code"`
			Name     string `json:"name"`
			Password string `json:"password"`
		}
		if err := ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		token, err := a.Auth.Setup(in.Code, in.Name, in.Password, a.Access.ClientAddr(c.R))
		if err != nil {
			return nil, err
		}
		a.SetCookie(c, token)
		c.User = auth.Principal{Name: in.Name, Kind: "user"}
		return nil, nil
	})

	a.Handle("POST /api/login", auth.PermPublic, func(c *Call) (any, error) {
		var in struct {
			Name     string `json:"name"`
			Password string `json:"password"`
		}
		if err := ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		addr := a.Access.ClientAddr(c.R)
		signin, err := a.Auth.Login(in.Name, in.Password, addr)
		if errors.Is(err, auth.ErrWrongLogin) {
			// Only real names: something else may be a password typed in the
			// wrong box.
			a.Audit.Write(auth.AuditEntry{User: a.Auth.AccountName(in.Name), Kind: "user", Address: addr, Action: "failed sign-in"})
		}
		if err != nil {
			return nil, err
		}
		if signin.Challenge != "" {
			c.Unchanged = true // nobody is signed in yet
			if signin.Note {
				a.Audit.Write(auth.AuditEntry{User: signin.User.Name, Kind: "user", Address: addr, Action: "password accepted, code asked for"})
			}
			return map[string]string{"challenge": signin.Challenge}, nil
		}
		return nil, a.SignedIn(c, signin)
	})

	a.Handle("POST /api/login/code", auth.PermPublic, func(c *Call) (any, error) {
		var in struct {
			Challenge string `json:"challenge"`
			Code      string `json:"code"`
		}
		if err := ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		addr := a.Access.ClientAddr(c.R)
		name := a.Auth.Challenged(in.Challenge)
		signin, err := a.Auth.LoginCode(in.Challenge, in.Code, addr)
		if errors.Is(err, auth.ErrWrongCode) {
			a.Audit.Write(auth.AuditEntry{User: name, Kind: "user", Address: addr, Action: "failed sign-in code"})
		}
		if err != nil {
			return nil, err
		}
		return nil, a.SignedIn(c, signin)
	})

	a.Handle("POST /api/logout", auth.PermView, func(c *Call) (any, error) {
		a.Auth.Logout(c.token())
		a.SetCookie(c, "")
		return nil, nil
	})

	a.Handle("POST /api/two-step", auth.PermView, func(c *Call) (any, error) {
		var in struct {
			Password string `json:"password"`
		}
		if err := ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		started, err := a.Auth.StartTwoStep(c.User.Name, in.Password, a.Access.ClientAddr(c.R))
		if err != nil {
			return nil, err
		}
		code, err := qr.Encode(started.URI, qr.M)
		if err != nil {
			return nil, err
		}
		// The page draws it: one row a text, with 1 for a dark square.
		rows := make([]string, code.Size)
		for y := range rows {
			row := make([]byte, code.Size)
			for x := range row {
				row[x] = '0'
				if code.Black(x, y) {
					row[x] = '1'
				}
			}
			rows[y] = string(row)
		}
		return struct {
			Secret string   `json:"secret"`
			URI    string   `json:"uri"`
			QR     []string `json:"qr"`
		}{started.Secret, started.URI, rows}, nil
	})

	a.Handle("POST /api/two-step/confirm", auth.PermView, func(c *Call) (any, error) {
		var in struct {
			Code string `json:"code"`
		}
		if err := ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		recovery, token, err := a.Auth.ConfirmTwoStep(c.User.Name, in.Code, a.Access.ClientAddr(c.R))
		if err != nil {
			return nil, err
		}
		a.SetCookie(c, token)
		return map[string][]string{"recovery": recovery}, nil
	})

	a.Handle("DELETE /api/two-step", auth.PermView, func(c *Call) (any, error) {
		var in struct {
			Password string `json:"password"`
			Code     string `json:"code"`
		}
		if err := ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		return nil, a.Auth.StopTwoStep(c.User.Name, in.Password, in.Code, a.Access.ClientAddr(c.R))
	})

	a.Handle("POST /api/password", auth.PermView, func(c *Call) (any, error) {
		var in struct {
			Current string `json:"current"`
			New     string `json:"new"`
		}
		if err := ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		token, err := a.Auth.ChangePassword(c.User.Name, in.Current, in.New, a.Access.ClientAddr(c.R))
		if err != nil {
			return nil, err
		}
		a.SetCookie(c, token)
		return nil, nil
	})

	a.Handle("GET /api/users", auth.PermManage, func(*Call) (any, error) { return a.Auth.Users(), nil })

	a.Handle("POST /api/users", auth.PermManage, func(c *Call) (any, error) {
		var in struct {
			Name     string `json:"name"`
			Password string `json:"password"`
			Role     string `json:"role"`
		}
		if err := ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.Detail = in.Name + " as " + in.Role
		return a.Auth.AddUser(in.Name, in.Password, in.Role)
	})

	a.Handle("PATCH /api/users/{name}", auth.PermManage, func(c *Call) (any, error) {
		var in struct {
			Role     string `json:"role"`
			Password string `json:"password"`
			Audit    *bool  `json:"audit"`
			// TwoStep can only be turned off here.
			TwoStep *bool `json:"twoStep"`
			// Unlink removes the account's single sign-on links.
			Unlink bool `json:"unlink"`
		}
		if err := ReadJSON(c.R, &in); err != nil {
			return nil, err
		}
		c.Detail = c.R.PathValue("name")
		if in.Role != "" {
			c.Detail += ", role " + in.Role
		}
		if in.Password != "" {
			c.Detail += ", new password"
		}
		if in.TwoStep != nil {
			if *in.TwoStep {
				return nil, apierr.Invalid("only the account itself can turn two-step sign-in on")
			}
			if strings.EqualFold(c.R.PathValue("name"), c.User.Name) {
				return nil, apierr.Invalid("turn your own off under Account, with your password and a code")
			}
			c.Detail += ", two-step sign-in off"
		}
		// First, as it checks what was asked and changes nothing on an error.
		if err := a.Auth.UpdateUser(c.R.PathValue("name"), in.Role, in.Password); err != nil {
			return nil, err
		}
		if in.Unlink {
			c.Detail += ", single sign-on unlinked"
			if err := a.Auth.Unlink(c.R.PathValue("name"), ""); err != nil {
				return nil, err
			}
		}
		if in.TwoStep != nil {
			if err := a.Auth.RemoveTwoStep(c.R.PathValue("name")); err != nil {
				return nil, err
			}
		}
		if in.Audit == nil {
			return nil, nil
		}
		c.Detail += fmt.Sprintf(", may read the audit log: %t", *in.Audit)
		return nil, a.Auth.AllowAudit(c.R.PathValue("name"), *in.Audit)
	})

	a.Handle("DELETE /api/users/{name}", auth.PermManage, func(c *Call) (any, error) {
		c.Detail = c.R.PathValue("name")
		return nil, a.Auth.DeleteUser(c.R.PathValue("name"))
	})
}

// SignedIn gives the browser its session.
func (a *API) SignedIn(c *Call, signin auth.Signin) error {
	if signin.User.Role != auth.RoleAdmin && !a.changes.take(signin.User.Name, a.Auth.Now()) {
		a.Auth.Logout(signin.Token)
		return errTooManyChanges
	}
	a.SetCookie(c, signin.Token)
	c.User = auth.Principal{Name: signin.User.Name, Kind: "user"}
	return nil
}

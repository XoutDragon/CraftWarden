package paneltest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"craftwarden/internal/auth"
	"craftwarden/internal/fakes"
	"craftwarden/internal/webapi"
)

// Password is every test account's.
const Password = "correct horse battery"

// Panel is a panel's routes, for sending requests to.
type Panel struct{ *webapi.API }

// Accounts are the accounts in a data folder.
func Accounts(t *testing.T, dir string) *auth.Auth {
	t.Helper()
	a, err := auth.New(dir)
	fakes.Must(t, err)
	a.Rounds = 100 // the real count makes tests with -race crawl
	return a
}

// Do sends a request as the page would, and returns the status and body.
func (p Panel) Do(method, path, body string, cookie *http.Cookie, edit ...func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://localhost:8080"+path, strings.NewReader(body))
	if cookie != nil {
		r.AddCookie(cookie)
	}
	for _, f := range edit {
		f(r)
	}
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	return w
}

// Want fails the test if the answer has another status.
func Want(t *testing.T, w *httptest.ResponseRecorder, code int) {
	t.Helper()
	if w.Code != code {
		t.Fatalf("got %d, want %d: %s", w.Code, code, w.Body)
	}
}

// CookieOf is the session an answer began.
func CookieOf(t *testing.T, w *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == webapi.SessionCookie && c.Value != "" {
			return c
		}
	}
	t.Fatalf("no session cookie: %d %s", w.Code, w.Body)
	return nil
}

// SetupBody is a request to make the first account.
func SetupBody(code, name string) string {
	return fmt.Sprintf(`{"code":%q,"name":%q,"password":%q}`, code, name, Password)
}

// MustSetup makes the first account and signs in.
func (p Panel) MustSetup(t *testing.T) *http.Cookie {
	t.Helper()
	w := p.Do("POST", "/api/setup", SetupBody(p.Auth.SetupCode(), "admin"), nil)
	Want(t, w, 204)
	return CookieOf(t, w)
}

// Login signs in.
func (p Panel) Login(t *testing.T, name, password string) *http.Cookie {
	t.Helper()
	w := p.Do("POST", "/api/login", fmt.Sprintf(`{"name":%q,"password":%q}`, name, password), nil)
	Want(t, w, 204)
	return CookieOf(t, w)
}

// SignedIn makes an admin, an operator and a viewer and signs each in.
func SignedIn(t *testing.T, p Panel) (admin, operator, viewer *http.Cookie) {
	t.Helper()
	admin = p.MustSetup(t)
	for name, role := range map[string]string{"olive": auth.RoleOperator, "vic": auth.RoleViewer} {
		Want(t, p.Do("POST", "/api/users", fmt.Sprintf(`{"name":%q,"password":%q,"role":%q}`, name, Password, role), admin), 200)
	}
	return admin, p.Login(t, "olive", Password), p.Login(t, "vic", Password)
}

// AddPlugin stores a plugin's package and installs it on the servers.
func (p Panel) AddPlugin(t *testing.T, admin *http.Cookie, pkg []byte, servers ...string) {
	t.Helper()
	w := p.Do("POST", "/api/plugins/upload", string(pkg), admin)
	Want(t, w, 200)
	var up struct {
		UploadID, ID string
		Permissions  []auth.Permission
	}
	fakes.Must(t, json.Unmarshal(w.Body.Bytes(), &up))
	Want(t, p.Do("POST", "/api/plugins", `{"uploadId":"`+up.UploadID+`"}`, admin), 204)
	for _, s := range servers {
		body, _ := json.Marshal(map[string]any{"plugin": up.ID, "permissions": up.Permissions})
		Want(t, p.Do("POST", "/api/servers/"+s+"/plugins", string(body), admin), 204)
	}
}

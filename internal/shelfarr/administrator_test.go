package shelfarr

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestEnsureAdministratorRenamesTheOriginalAccount(t *testing.T) {
	for _, collision := range []bool{false, true} {
		name := "preserves account ID and repeats without writes"
		if collision {
			name = "rejects a username owned by a reader"
		}
		t.Run(name, func(t *testing.T) {
			const username = "fixture_master"
			current, writes := legacyUsername, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /session/new", "GET /admin/users/17/edit":
					fmt.Fprint(w, `<meta name="csrf-token" content="csrf">`)
				case "POST /session":
					if r.FormValue("username") != current {
						http.Redirect(w, r, "/session/new", 302)
						return
					}
					http.SetCookie(w, &http.Cookie{Name: "session", Value: current, Path: "/"})
					http.Redirect(w, r, "/", 302)
				case "GET /admin/settings":
					if cookie, err := r.Cookie("session"); err != nil || cookie.Value != current {
						http.Redirect(w, r, "/session/new", 302)
					}
				case "GET /admin/users":
					fmt.Fprintf(w, `<table><tr><td>Household</td><td>%s</td><td><span>Admin</span></td><td><a href="/admin/users/17/edit">Edit</a></td></tr>`, current)
					if collision {
						fmt.Fprintf(w, `<tr><td>Reader</td><td>%s</td><td>User</td><td><a href="/admin/users/22/edit">Edit</a></td></tr>`, username)
					}
					fmt.Fprint(w, "</table>")
				case "PATCH /admin/users/17":
					if err := r.ParseForm(); err != nil || r.Header.Get("X-CSRF-Token") != "csrf" || len(r.PostForm) != 1 || r.FormValue("user[username]") != username {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					current = username
					writes++
					http.Redirect(w, r, "/admin/users", 302)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			client := New(server.URL, server.Client(), username)
			err := client.EnsureAdministrator(context.Background(), "fixture-password")
			if collision {
				if err == nil || current != legacyUsername || writes != 0 {
					t.Fatalf("expected collision error without writes, got %v and %d writes", err, writes)
				}
				return
			}
			if err != nil || current != username || writes != 1 {
				t.Fatalf("expected a single rename, got %v and %d writes", err, writes)
			}
			if err := client.EnsureAdministrator(context.Background(), "fixture-password"); err != nil || writes != 1 {
				t.Fatalf("repeat changed the account, got %v and %d writes", err, writes)
			}
		})
	}
}

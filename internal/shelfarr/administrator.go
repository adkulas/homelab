package shelfarr

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

var ErrLoginRejected = errors.New("Shelfarr rejected the local login")
var userEditPath = regexp.MustCompile(`^/admin/users/[1-9][0-9]*/edit$`)

func (c *Client) EnsureAdministrator(ctx context.Context, password string) error {
	if c.username == legacyUsername {
		return c.signIn(ctx, password)
	}
	err := c.verifyAdministrator(ctx, password)
	if err == nil || !errors.Is(err, ErrLoginRejected) {
		return err
	}

	legacy := New(c.base, &c.http, legacyUsername)
	if err := legacy.AdministratorSession(ctx, password); err != nil {
		return fmt.Errorf("authenticate the existing Shelfarr administrator for the username migration: %w", err)
	}
	status, _, body, err := legacy.request(ctx, http.MethodGet, "/admin/users", "", nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("read Shelfarr administrator accounts: HTTP %d", status)
	}
	path, err := legacyAdministratorEditPath(body, c.username)
	if err != nil {
		return err
	}
	csrf, err := legacy.formToken(ctx, path)
	if err != nil {
		return err
	}
	status, location, _, err := legacy.request(ctx, http.MethodPatch, strings.TrimSuffix(path, "/edit"), csrf, url.Values{
		"user[username]": {c.username},
	})
	if err != nil {
		return err
	}
	if (status != http.StatusFound && status != http.StatusSeeOther) || !hasPath(location, "/admin/users") {
		return fmt.Errorf("rename the existing Shelfarr administrator: HTTP %d", status)
	}
	return c.verifyAdministrator(ctx, password)
}

func (c *Client) verifyAdministrator(ctx context.Context, password string) error {
	if err := c.AdministratorSession(ctx, password); err != nil {
		return err
	}
	status, _, _, err := c.request(ctx, http.MethodGet, settingsPath, "", nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("verify Shelfarr administrator access: HTTP %d", status)
	}
	return nil
}

func legacyAdministratorEditPath(body, target string) (string, error) {
	document, err := html.Parse(strings.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("read Shelfarr administrator accounts")
	}
	var paths []string
	for row := range document.Descendants() {
		if row.Data != "tr" || row.Type != html.ElementNode {
			continue
		}
		var cells []*html.Node
		for cell := row.FirstChild; cell != nil; cell = cell.NextSibling {
			if cell.Type == html.ElementNode && cell.Data == "td" {
				cells = append(cells, cell)
			}
		}
		if len(cells) < 3 {
			continue
		}
		username := cellText(cells[1])
		if username == target {
			return "", fmt.Errorf("the configured Shelfarr administrator username already belongs to an existing account")
		}
		if username != legacyUsername || !strings.EqualFold(cellText(cells[2]), "admin") {
			continue
		}
		for node := range row.Descendants() {
			if node.Type != html.ElementNode || node.Data != "a" {
				continue
			}
			for _, attr := range node.Attr {
				if attr.Key == "href" && userEditPath.MatchString(attr.Val) {
					paths = append(paths, attr.Val)
				}
			}
		}
	}
	if len(paths) != 1 {
		return "", fmt.Errorf("could not identify exactly one legacy Shelfarr administrator to rename")
	}
	return paths[0], nil
}

func cellText(node *html.Node) string {
	var text strings.Builder
	for element := range node.Descendants() {
		if element.Type == html.TextNode {
			text.WriteString(element.Data)
		}
	}
	return strings.TrimSpace(text.String())
}

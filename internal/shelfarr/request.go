package shelfarr

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

var bookRequestPath = regexp.MustCompile(`^/requests/[1-9][0-9]*$`)

func (c *Client) RequestAudiobook(ctx context.Context, username, password, workID, title, author string) (string, error) {
	return c.requestBook(ctx, username, password, workID, title, author, "audiobook")
}

func (c *Client) RequestEbook(ctx context.Context, username, password, workID, title, author string) (string, error) {
	return c.requestBook(ctx, username, password, workID, title, author, "ebook")
}

func (c *Client) requestBook(ctx context.Context, username, password, workID, title, author, format string) (string, error) {
	if err := c.signInAs(ctx, username, password); err != nil {
		return "", err
	}
	csrf, err := c.formToken(ctx, "/search")
	if err != nil {
		return "", err
	}
	status, location, _, err := c.request(ctx, http.MethodPost, "/requests", csrf, url.Values{
		"work_id": {workID}, "title": {title}, "author": {author},
		"book_type": {format}, "content_kind": {"book"},
	})
	if err != nil {
		return "", err
	}
	path, err := url.Parse(location)
	if err != nil || path.RawQuery != "" || !bookRequestPath.MatchString(path.Path) ||
		(status != http.StatusFound && status != http.StatusSeeOther) {
		return "", fmt.Errorf("Shelfarr did not create the %s request (HTTP %d)", format, status)
	}
	return path.Path, nil
}

func (c *Client) RequestHasNotice(ctx context.Context, path, notice string) (bool, error) {
	body, err := c.requestDetail(ctx, path)
	return strings.Contains(body, notice), err
}

var resultScore = regexp.MustCompile(`^Score:\s*(\d+)%$`)

func (c *Client) CompetingReleases(ctx context.Context, path string) (bool, error) {
	body, err := c.requestDetail(ctx, path)
	if err != nil {
		return false, err
	}
	page, err := html.Parse(strings.NewReader(body))
	if err != nil {
		return false, fmt.Errorf("read Shelfarr search results")
	}
	eligible := map[string]bool{}
	for row := range page.Descendants() {
		id, exists := attribute(row, "data-search-result-id")
		if !exists || id == "" {
			continue
		}
		for node := range row.Descendants() {
			score := resultScore.FindStringSubmatch(strings.TrimSpace(node.Data))
			if node.Type != html.TextNode || len(score) == 0 {
				continue
			}
			value, _ := strconv.Atoi(score[1])
			if value >= 90 {
				eligible[id] = true
			}
		}
	}
	return len(eligible) >= 2, nil
}

func (c *Client) AdministratorSession(ctx context.Context, password string) error {
	return c.signIn(ctx, password)
}

func (c *Client) RequestCompleted(ctx context.Context, path string) (bool, error) {
	body, err := c.requestDetail(ctx, path)
	if err != nil {
		return false, err
	}
	page, err := html.Parse(strings.NewReader(body))
	if err != nil {
		return false, fmt.Errorf("read Shelfarr request status")
	}
	for node := range page.Descendants() {
		role, _ := attribute(node, "role")
		if node.Data == "span" && role == "status" {
			if node.FirstChild != nil && strings.TrimSpace(node.FirstChild.Data) == "Completed" {
				return true, nil
			}
			return false, nil
		}
	}
	return false, fmt.Errorf("Shelfarr request detail did not expose its status")
}

func (c *Client) requestDetail(ctx context.Context, path string) (string, error) {
	if !bookRequestPath.MatchString(path) {
		return "", fmt.Errorf("invalid Shelfarr request path")
	}
	status, _, body, err := c.request(ctx, http.MethodGet, path, "", nil)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("Shelfarr request detail returned HTTP %d", status)
	}
	return body, nil
}

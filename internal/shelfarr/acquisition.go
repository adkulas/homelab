package shelfarr

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

const downloadClientsPath = "/admin/download_clients"
const downloadClientName = "Media Stack Books"

type Acquisition struct {
	ProwlarrKey         string
	QBittorrentURL      string
	QBittorrentUsername string
	QBittorrentPassword string
}

func bookAcquisitionSettings() map[string]string {
	return map[string]string{
		"indexer_provider":                 "prowlarr",
		"prowlarr_url":                     "http://prowlarr:9696",
		"prowlarr_tags":                    "",
		"auto_approve_requests":            "true",
		"auto_select_enabled":              "true",
		"auto_select_confidence_threshold": "90",
		"auto_select_min_seeders":          "1",
		"max_retries":                      "10",
		"retry_base_delay_hours":           "24",
		"retry_max_delay_days":             "7",
		"anna_archive_enabled":             "false",
		"zlibrary_enabled":                 "false",
		"librivox_enabled":                 "false",
		"gutenberg_enabled":                "false",
		"ebooks_com_enabled":               "false",
		"completed_download_import_mode":   "hardlink",
		"audiobook_output_path":            "/data/books/audiobooks",
		"audiobook_path_template":          "{author}/{series/}{title}",
		"ebook_path_template":              "{author}/{title}",
		"ebook_output_path":                "/data/books/ebooks/ready",
	}
}

func (c *Client) ReconcileAcquisition(ctx context.Context, password string, config Acquisition) error {
	if err := c.signIn(ctx, password); err != nil {
		return err
	}
	if err := c.reconcileDownloadClient(ctx, config); err != nil {
		return err
	}
	settings := url.Values{}
	for name, value := range bookAcquisitionSettings() {
		settings.Set("settings["+name+"]", value)
	}
	settings.Set("settings[prowlarr_api_key]", config.ProwlarrKey)
	return c.saveSettings(ctx, settings)
}

var downloadClientEditPath = regexp.MustCompile(`^/admin/download_clients/[0-9]+/edit$`)

func (c *Client) reconcileDownloadClient(ctx context.Context, config Acquisition) error {
	status, _, body, err := c.request(ctx, http.MethodGet, downloadClientsPath, "", nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("Shelfarr download clients returned HTTP %d", status)
	}
	page, err := html.Parse(strings.NewReader(body))
	if err != nil {
		return fmt.Errorf("read Shelfarr download clients")
	}
	editor := downloadClientsPath + "/new"
	method, target := http.MethodPost, downloadClientsPath
	for row := range page.Descendants() {
		if row.Data != "tr" {
			continue
		}
		named, editPath := false, ""
		for node := range row.Descendants() {
			if node.Type == html.TextNode && strings.TrimSpace(node.Data) == downloadClientName {
				named = true
			}
			if href, _ := attribute(node, "href"); downloadClientEditPath.MatchString(href) {
				editPath = href
			}
		}
		if !named {
			continue
		}
		if editPath == "" || method == http.MethodPatch {
			return fmt.Errorf("Shelfarr has an ambiguous %s download client", downloadClientName)
		}
		editor, method, target = editPath, http.MethodPatch, strings.TrimSuffix(editPath, "/edit")
	}
	csrf, err := c.formToken(ctx, editor)
	if err != nil {
		return err
	}
	status, location, _, err := c.request(ctx, method, target, csrf, url.Values{
		"download_client[name]":          {downloadClientName},
		"download_client[client_type]":   {"qbittorrent"},
		"download_client[url]":           {config.QBittorrentURL},
		"download_client[username]":      {config.QBittorrentUsername},
		"download_client[password]":      {config.QBittorrentPassword},
		"download_client[category]":      {"books"},
		"download_client[download_path]": {"/data/torrents/books"},
		"download_client[enabled]":       {"1"},
	})
	if err != nil {
		return err
	}
	if (status != http.StatusFound && status != http.StatusSeeOther) || !hasPath(location, downloadClientsPath) {
		return fmt.Errorf("Shelfarr did not save the books download client (HTTP %d)", status)
	}
	return nil
}

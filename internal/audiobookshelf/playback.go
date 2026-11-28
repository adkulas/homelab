package audiobookshelf

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

type LibrarySession struct {
	client      Client
	token       string
	libraryPath string
}

func (c Client) OpenLibrary(ctx context.Context, credentials Credentials) (LibrarySession, error) {
	token, err := c.signIn(ctx, credentials)
	if err != nil {
		return LibrarySession{}, err
	}
	lib, err := c.findLibrary(ctx, token)
	if err != nil {
		return LibrarySession{}, err
	}
	if lib == nil {
		return LibrarySession{}, fmt.Errorf("Audiobookshelf did not expose the configured Audiobooks library")
	}
	return LibrarySession{client: c, token: token, libraryPath: "/api/libraries/" + url.PathEscape(lib.ID)}, nil
}

func (s LibrarySession) Scan(ctx context.Context) error {
	return s.client.request(ctx, http.MethodPost, s.libraryPath+"/scan", s.token, nil, nil)
}

type Item struct {
	ID        string
	Path      string
	IsMissing bool
	IsInvalid bool
	Media     struct {
		Metadata   struct{ Title string }
		AudioFiles []struct{ Metadata struct{ Path string } }
	}
}

func (s LibrarySession) Items(ctx context.Context) ([]Item, error) {
	var list struct{ Results []Item }
	err := s.client.request(ctx, http.MethodGet, s.libraryPath+"/items", s.token, nil, &list)
	return list.Results, err
}

func (s LibrarySession) Item(ctx context.Context, id string) (Item, error) {
	var item Item
	err := s.client.request(ctx, http.MethodGet, "/api/items/"+url.PathEscape(id)+"?expanded=1", s.token, nil, &item)
	return item, err
}

func (s LibrarySession) Play(ctx context.Context, id string) error {
	var session struct{ AudioTracks []struct{ ContentURL string } }
	if err := s.client.request(ctx, http.MethodPost, "/api/items/"+url.PathEscape(id)+"/play", s.token,
		map[string]any{"forceDirectPlay": true, "supportedMimeTypes": []string{"audio/mpeg", "audio/mp4", "audio/flac", "audio/aac", "audio/ogg", "audio/wav"}, "mediaPlayer": "html5"}, &session); err != nil {
		return err
	}
	if len(session.AudioTracks) == 0 {
		return fmt.Errorf("Audiobookshelf returned no playable audio")
	}
	for _, track := range session.AudioTracks {
		link, err := url.Parse(track.ContentURL)
		if err != nil || !strings.HasPrefix(link.Path, "/") || link.IsAbs() || link.Host != "" || strings.HasPrefix(track.ContentURL, "//") {
			return fmt.Errorf("Audiobookshelf returned an invalid track URL")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.client.URL+track.ContentURL, nil)
		if err != nil {
			return fmt.Errorf("build track request")
		}
		req.Header.Set("Authorization", "Bearer "+s.token)
		req.Header.Set("Range", "bytes=0-1023")
		client := *s.client.HTTP
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := client.Do(req)
		if err != nil {
			return fmt.Errorf("Audiobookshelf track request failed")
		}
		n, readErr := io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
		resp.Body.Close()
		if (resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent) || readErr != nil || n == 0 {
			return fmt.Errorf("Audiobookshelf track did not serve playable bytes (HTTP %d)", resp.StatusCode)
		}
	}
	return nil
}

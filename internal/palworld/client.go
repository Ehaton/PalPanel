// Package palworld is a client for the dedicated server's REST API
// (https://docs.palworldgame.com/category/rest-api).
package palworld

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Client talks to one server's REST API.
type Client struct {
	BaseURL string
	// Password returns the AdminPassword; it is read on each call so edits take effect.
	Password func() (string, error)
	HTTP     *http.Client
}

// New returns a client with a short timeout suited to localhost.
func New(baseURL string, password func() (string, error)) *Client {
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), Password: password, HTTP: &http.Client{Timeout: 10 * time.Second}}
}

// Player is one entry from /players.
type Player struct {
	Name          string  `json:"name"`
	AccountName   string  `json:"accountName"`
	PlayerID      string  `json:"playerId"`
	UserID        string  `json:"userId"`
	IP            string  `json:"ip"`
	Ping          float64 `json:"ping"`
	LocationX     float64 `json:"location_x"`
	LocationY     float64 `json:"location_y"`
	Level         int     `json:"level"`
	BuildingCount int     `json:"building_count"`
}

// Info is /info.
type Info struct {
	Version     string `json:"version"`
	ServerName  string `json:"servername"`
	Description string `json:"description"`
	WorldGUID   string `json:"worldguid"`
}

// Metrics is /metrics.
type Metrics struct {
	ServerFPS        float64 `json:"serverfps"`
	ServerFPSAverage float64 `json:"serverfpsaverage"`
	ServerFrameTime  float64 `json:"serverframetime"`
	CurrentPlayers   int     `json:"currentplayernum"`
	MaxPlayers       int     `json:"maxplayernum"`
	Uptime           int64   `json:"uptime"`
	Days             int     `json:"days"`
	BaseCamps        int     `json:"basecampnum"`
}

func (c *Client) do(ctx context.Context, method, path string, body any, out any) error {
	pw, err := c.Password()
	if err != nil {
		return fmt.Errorf("read AdminPassword: %w", err)
	}
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+"/v1/api/"+path, rd)
	if err != nil {
		return err
	}
	req.SetBasicAuth("admin", pw)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode == http.StatusUnauthorized {
		return fmt.Errorf("REST API rejected the AdminPassword (restart the server after changing it)")
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("REST API %s %s: %s %s", method, path, resp.Status, strings.TrimSpace(string(data)))
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

// Info returns server name and version.
func (c *Client) Info(ctx context.Context) (Info, error) {
	var i Info
	return i, c.do(ctx, http.MethodGet, "info", nil, &i)
}

// Metrics returns FPS, player counts, and uptime.
func (c *Client) Metrics(ctx context.Context) (Metrics, error) {
	var m Metrics
	return m, c.do(ctx, http.MethodGet, "metrics", nil, &m)
}

// Players lists who is online.
func (c *Client) Players(ctx context.Context) ([]Player, error) {
	var r struct {
		Players []Player `json:"players"`
	}
	err := c.do(ctx, http.MethodGet, "players", nil, &r)
	if r.Players == nil {
		r.Players = []Player{}
	}
	return r.Players, err
}

// Announce broadcasts a message to everyone online.
func (c *Client) Announce(ctx context.Context, msg string) error {
	return c.do(ctx, http.MethodPost, "announce", map[string]string{"message": msg}, nil)
}

// Kick disconnects a player.
func (c *Client) Kick(ctx context.Context, userID, msg string) error {
	return c.do(ctx, http.MethodPost, "kick", map[string]string{"userid": userID, "message": msg}, nil)
}

// Ban bans a player by user ID.
func (c *Client) Ban(ctx context.Context, userID, msg string) error {
	return c.do(ctx, http.MethodPost, "ban", map[string]string{"userid": userID, "message": msg}, nil)
}

// Unban lifts a ban.
func (c *Client) Unban(ctx context.Context, userID string) error {
	return c.do(ctx, http.MethodPost, "unban", map[string]string{"userid": userID}, nil)
}

// Save writes the world to disk.
func (c *Client) Save(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "save", nil, nil)
}

// Shutdown asks the server to stop after waitSeconds, showing msg to players.
func (c *Client) Shutdown(ctx context.Context, waitSeconds int, msg string) error {
	return c.do(ctx, http.MethodPost, "shutdown", map[string]any{"waittime": waitSeconds, "message": msg}, nil)
}

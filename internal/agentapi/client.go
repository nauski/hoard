// Package agentapi is a typed client of the running hoard-agent's local HTTP
// API (internal/agent/server.go). The command line and the terminal UI use it;
// neither runs restic nor reads the agent's config file.
package agentapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/nauski/hoard/internal/agent"
	"github.com/nauski/hoard/internal/config"
	"github.com/nauski/hoard/internal/restic"
)

// DefaultAgent is where the agent listens unless told otherwise.
const DefaultAgent = "http://127.0.0.1:7420"

// Status is the agent's GET /api/status answer.
type Status struct {
	Version         string                 `json:"version"`
	Config          agent.Config           `json:"config"`
	Running         bool                   `json:"running"`
	LastRun         agent.RunResult        `json:"last_run"`
	Live            agent.Live             `json:"live"`
	Now             time.Time              `json:"now"`
	NextRun         *time.Time             `json:"next_run,omitempty"`
	Effective       *agent.Config          `json:"effective,omitempty"`
	IgnoredExcludes []string               `json:"ignored_excludes,omitempty"`
	OffsiteStorages []agent.OffsiteStorage `json:"offsite_storages"`
	OffsiteServer   []string               `json:"offsite_server"`
}

// Used is the configuration backups run with: the server's settings combined
// with the local ones when the server manages this machine.
func (s *Status) Used() agent.Config {
	if s.Effective != nil {
		return *s.Effective
	}
	return s.Config
}

// Managed is the server's settings when the server manages this machine, else nil.
func (s *Status) Managed() *config.ManagedSettings {
	if s.Config.RemoteManagement {
		return s.Config.Managed
	}
	return nil
}

// Error is a failed call. Network means the agent did not answer at all.
type Error struct {
	Status  int
	Msg     string
	Network bool
}

func (e *Error) Error() string { return e.Msg }

// Unreachable reports whether err means the agent did not answer.
func Unreachable(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Network
}

// StatusOf returns the HTTP status of a failed call, 0 when there was none.
func StatusOf(err error) int {
	var e *Error
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// Client talks to one agent.
type Client struct {
	Base string
	HTTP *http.Client
}

// New returns a client of the agent at base (DefaultAgent when empty). Calls
// have no timeout of their own: the caller's context limits them, because a
// search or a delete can take minutes.
func New(base string) *Client {
	if base == "" {
		base = DefaultAgent
	}
	return &Client{Base: strings.TrimRight(base, "/"), HTTP: &http.Client{}}
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, rd)
	if err != nil {
		return &Error{Msg: err.Error()}
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return &Error{Msg: "the agent did not answer in time", Network: true}
		}
		return &Error{Msg: "the agent did not answer", Network: true}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error string `json:"error"`
		}
		msg := fmt.Sprintf("the agent answered %d", resp.StatusCode)
		if json.Unmarshal(raw, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		return &Error{Status: resp.StatusCode, Msg: msg}
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return &Error{Status: resp.StatusCode, Msg: "the agent's answer could not be read: " + err.Error()}
		}
	}
	return nil
}

func q(path string, kv ...string) string {
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] != "" {
			v.Set(kv[i], kv[i+1])
		}
	}
	if len(v) == 0 {
		return path
	}
	return path + "?" + v.Encode()
}

func (c *Client) Status(ctx context.Context) (*Status, error) {
	var s Status
	return &s, c.do(ctx, "GET", "/api/status", nil, &s)
}

func (c *Client) Config(ctx context.Context) (*agent.Config, error) {
	var cfg agent.Config
	return &cfg, c.do(ctx, "GET", "/api/config", nil, &cfg)
}

// SetConfig sends only the fields in patch; the agent keeps every other
// setting as it is.
func (c *Client) SetConfig(ctx context.Context, patch map[string]any) (*agent.Config, error) {
	var cfg agent.Config
	return &cfg, c.do(ctx, "POST", "/api/config", patch, &cfg)
}

// Snapshots lists this machine's backups, newest first.
func (c *Client) Snapshots(ctx context.Context) ([]restic.Snapshot, error) {
	var s []restic.Snapshot
	return s, c.do(ctx, "GET", "/api/snapshots", nil, &s)
}

func (c *Client) Browse(ctx context.Context, path string) (agent.BrowseResult, error) {
	var r agent.BrowseResult
	return r, c.do(ctx, "GET", q("/api/browse", "path", path), nil, &r)
}

func (c *Client) Ls(ctx context.Context, id, path string) ([]restic.LsEntry, error) {
	var l []restic.LsEntry
	return l, c.do(ctx, "GET", q("/api/ls", "id", id, "path", path), nil, &l)
}

func (c *Client) Find(ctx context.Context, name string) ([]restic.Found, error) {
	var f []restic.Found
	return f, c.do(ctx, "GET", q("/api/find", "q", name), nil, &f)
}

func (c *Client) Backup(ctx context.Context) error {
	return c.do(ctx, "POST", "/api/backup", map[string]any{}, nil)
}

// Control is "pause", "resume" or "cancel".
func (c *Client) Control(ctx context.Context, action string) error {
	return c.do(ctx, "POST", "/api/backup/"+action, map[string]any{}, nil)
}

// RestoreRequest is the body of POST /api/restore. Mode is "folder" (into
// Target) or "inplace" (over the original files; Target unused).
type RestoreRequest struct {
	ID     string `json:"id"`
	Path   string `json:"path,omitempty"`
	Target string `json:"target,omitempty"`
	Mode   string `json:"mode"`
}

func (c *Client) Restore(ctx context.Context, r RestoreRequest) error {
	return c.do(ctx, "POST", "/api/restore", r, nil)
}

// RestorePath restores path from the newest backup that has it, beside the
// original (the agent picks PATH.restored-<timestamp>).
func (c *Client) RestorePath(ctx context.Context, path string) error {
	return c.do(ctx, "POST", "/api/restore-path", map[string]string{"path": path}, nil)
}

// Beside builds the request that restores path from backup id into a new
// folder next to it, as the agent's own restore-path does: a folder's contents
// go straight into PATH.restored-<time>, a file goes inside it. It returns the
// request and that folder.
func Beside(id, path string, isDir bool, now time.Time) (RestoreRequest, string) {
	to := path + ".restored-" + now.Format("20060102-150405")
	if isDir {
		return RestoreRequest{ID: id + ":" + path, Target: to, Mode: "folder"}, to
	}
	i := strings.LastIndex(path, "/")
	dir := path[:i]
	if dir == "" {
		dir = "/"
	}
	return RestoreRequest{ID: id + ":" + dir, Path: "/" + path[i+1:], Target: to, Mode: "folder"}, to
}

var fullID = regexp.MustCompile(`^[0-9a-f]{64}$`)

// DeleteBackup deletes one whole backup, named by its full id, from the
// server and every offsite storage.
func (c *Client) DeleteBackup(ctx context.Context, id string) error {
	if !fullID.MatchString(id) {
		return &Error{Msg: "not a full backup id, so nothing was sent"}
	}
	return c.do(ctx, "POST", "/api/delete-version", map[string]string{"id": id}, nil)
}

// PurgeFromBackup deletes path from the one backup named by its full id.
func (c *Client) PurgeFromBackup(ctx context.Context, path, id string) error {
	if !fullID.MatchString(id) || !strings.HasPrefix(path, "/") {
		return &Error{Msg: "this delete is incomplete, so nothing was sent"}
	}
	return c.do(ctx, "POST", "/api/purge", map[string]string{"path": path, "version": id}, nil)
}

// PurgeFromAll deletes path from every backup of this machine. The agent
// turns a body without a version into the server's explicit all:true.
func (c *Client) PurgeFromAll(ctx context.Context, path string) error {
	if !strings.HasPrefix(path, "/") {
		return &Error{Msg: "this delete is incomplete, so nothing was sent"}
	}
	return c.do(ctx, "POST", "/api/purge", map[string]string{"path": path}, nil)
}

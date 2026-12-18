package selfupdate

// GitHub Release 查询（只用标准库；支持私有部署/镜像时替换 APIBase）。

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	// DefaultRepo 发布仓库。
	DefaultRepo = "xgp2012/APIKK"
	// DefaultAPIBase GitHub API 根。
	DefaultAPIBase = "https://api.github.com"
	// maxReleaseBody 单个响应体上限，防止异常响应打爆内存。
	maxReleaseBody = 4 << 20
)

// Asset Release 里的一个产物。
type Asset struct {
	Name string
	URL  string
	Size int64
	// Digest GitHub 现在直接给 "sha256:<hex>"；旧资产为空，需要用 SHA256SUMS 校验。
	Digest string
}

// Release 一次发布。
type Release struct {
	Tag         string
	Version     Version
	Notes       string
	PublishedAt time.Time
	Assets      []Asset
}

// AssetByName 按文件名找产物。
func (r *Release) AssetByName(name string) (Asset, bool) {
	for _, a := range r.Assets {
		if a.Name == name {
			return a, true
		}
	}
	return Asset{}, false
}

// Client 查询 Release。
type Client struct {
	HTTP    *http.Client
	APIBase string
	Repo    string
	// Token 可选：提高速率上限（未鉴权 60 次/小时/IP）。
	Token string
}

// NewClient 用默认值构造；base 为空时用 https://api.github.com。
func NewClient(base, repo, token string) *Client {
	if strings.TrimSpace(base) == "" {
		base = DefaultAPIBase
	}
	if strings.TrimSpace(repo) == "" {
		repo = DefaultRepo
	}
	return &Client{
		HTTP:    &http.Client{Timeout: 30 * time.Second},
		APIBase: strings.TrimRight(base, "/"),
		Repo:    strings.Trim(repo, "/"),
		Token:   token,
	}
}

// Latest 查询最新正式版（GitHub 的 /releases/latest 本身不含预发布）。
func (c *Client) Latest(ctx context.Context) (*Release, error) {
	return c.getRelease(ctx, c.APIBase+"/repos/"+c.Repo+"/releases/latest")
}

// ByTag 查询指定 tag（不存在返回错误）。
func (c *Client) ByTag(ctx context.Context, tag string) (*Release, error) {
	tag = NormalizeTag(tag)
	if tag == "" {
		return nil, fmt.Errorf("版本号不能为空")
	}
	return c.getRelease(ctx, c.APIBase+"/repos/"+c.Repo+"/releases/tags/"+url.PathEscape(tag))
}

func (c *Client) getRelease(ctx context.Context, endpoint string) (*Release, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "gatehub-selfupdate")
	if c.Token == "" {
		c.Token = os.Getenv("GITHUB_TOKEN")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("查询发布信息失败: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReleaseBody))
	if err != nil {
		return nil, fmt.Errorf("读取发布信息失败: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("查询发布信息失败: HTTP %d %s", resp.StatusCode, apiError(body))
	}
	return parseRelease(body)
}

// apiError 抽取 GitHub 错误体里的 message，便于用户看懂（例如 404 仓库/发布不存在）。
func apiError(body []byte) string {
	var e struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &e); err == nil && e.Message != "" {
		return "（" + e.Message + "）"
	}
	return ""
}

func parseRelease(body []byte) (*Release, error) {
	var raw struct {
		TagName     string    `json:"tag_name"`
		Body        string    `json:"body"`
		Draft       bool      `json:"draft"`
		Prerelease  bool      `json:"prerelease"`
		PublishedAt time.Time `json:"published_at"`
		Assets      []struct {
			Name               string `json:"name"`
			Size               int64  `json:"size"`
			Digest             string `json:"digest"`
			BrowserDownloadURL string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("解析发布信息失败: %w", err)
	}
	if raw.TagName == "" {
		return nil, fmt.Errorf("发布信息里没有 tag_name")
	}
	rel := &Release{
		Tag:         raw.TagName,
		Version:     ParseVersion(raw.TagName),
		Notes:       raw.Body,
		PublishedAt: raw.PublishedAt,
	}
	for _, a := range raw.Assets {
		rel.Assets = append(rel.Assets, Asset{
			Name:   a.Name,
			URL:    a.BrowserDownloadURL,
			Size:   a.Size,
			Digest: a.Digest,
		})
	}
	if !rel.Version.Valid {
		return nil, fmt.Errorf("发布 tag %q 不是语义化版本", raw.TagName)
	}
	return rel, nil
}

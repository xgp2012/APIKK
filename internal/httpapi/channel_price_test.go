package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gatehub/gatehub/internal/auth"
	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/store/mem"
)

// channelPriceTestServer 用内存存储（真实种子数据）搭一个带管理员会话的服务器。
// 渠道价仓储直接接内存实现，因此这条测试同时覆盖「内存仓储语义 + 管理端校验」。
func channelPriceTestServer(t *testing.T) (*Server, *mem.Store, *model.Channel) {
	t.Helper()
	ctx := context.Background()
	cfg := config.Default()
	st, err := mem.Open(ctx, cfg)
	if err != nil {
		t.Fatalf("打开 mem store 失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	admin := &model.User{ID: 1, UUID: "admin-1", Username: "root", Role: model.RoleAdmin,
		Status: model.UserStatusActive, Group: "default"}
	fa := &fakeAuth{sessions: map[string]*auth.Principal{
		"tok-admin": {User: admin, Group: model.UserGroup{Name: "default", Ratio: 1}, Ratio: 1},
	}}
	srv := NewServer(Deps{Cfg: cfg, Store: st, Auth: fa})
	SetChannelPrices(st.ChannelPrices())
	t.Cleanup(func() { SetChannelPrices(nil) })

	// 种子数据不含渠道（本地 dev 由 config 注入），这里自建一个带 default 分组的渠道。
	ch := &model.Channel{
		Name:       "test-upstream",
		Type:       "openai",
		BaseURL:    "http://127.0.0.1:9100",
		APIKeyEnc:  []byte("test-key"),
		GroupNames: []string{"default"},
		Priority:   0,
		Weight:     1,
		Status:     model.ChannelStatusEnabled,
		MaxConns:   8,
		TimeoutMS:  5000,
	}
	if err := st.Channels().Create(ctx, ch); err != nil {
		t.Fatalf("创建测试渠道失败: %v", err)
	}
	if ch.ID == 0 {
		t.Fatalf("渠道应回填自增 ID")
	}
	return srv, st, ch
}

// uitoa 十进制字符串（测试内拼 JSON 用）。
func uitoa(v uint64) string { return strconv.FormatUint(v, 10) }

// nowUTC 当前 UTC 时间（渠道价查询按 effective_from <= now 过滤）。
func nowUTC() time.Time { return time.Now().UTC() }

func adminPost(t *testing.T, srv *Server, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer tok-admin")
	rr := httptest.NewRecorder()
	srv.Router().ServeHTTP(rr, req)
	return rr
}

// TestChannelPriceAdminCRUD 管理端写入 → 列表可见 → 删除 → 列表为空。
func TestChannelPriceAdminCRUD(t *testing.T) {
	srv, st, ch := channelPriceTestServer(t)

	body := `{"channel_id":` + uitoa(ch.ID) + `,"model_slug":"gpt-4o-mini","group":"default",
		"price_input":900,"price_output":3600}`
	rr := adminPost(t, srv, http.MethodPost, "/api/v1/admin/channel-prices", body)
	if rr.Code != http.StatusOK {
		t.Fatalf("写入渠道价状态码 = %d；want 200（body=%s）", rr.Code, rr.Body.String())
	}
	var created struct {
		ID        uint64 `json:"id"`
		ChannelID uint64 `json:"channel_id"`
		Group     string `json:"group"`
		Mode      string `json:"mode"`
		PriceIn   int64  `json:"price_input"`
		PriceOut  int64  `json:"price_output"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &created); err != nil {
		t.Fatalf("解析响应失败: %v（body=%s）", err, rr.Body.String())
	}
	if created.ID == 0 {
		t.Fatalf("应回填自增 ID，实际 %+v", created)
	}
	if created.Mode != model.PricingModePerToken {
		t.Fatalf("mode 默认值 = %q；want per_token", created.Mode)
	}
	if created.PriceIn != 900 || created.PriceOut != 3600 {
		t.Fatalf("价格被改写: %+v", created)
	}

	// 数据面读到的就是刚写的这条。
	got, err := st.ChannelPrices().Get(context.Background(), ch.ID, "gpt-4o-mini", "default", nowUTC())
	if err != nil || got == nil {
		t.Fatalf("查询渠道价失败: %v", err)
	}
	if got.PriceInput != 900 || got.PriceOutput != 3600 {
		t.Fatalf("落库价格 = %d/%d；want 900/3600", got.PriceInput, got.PriceOutput)
	}

	// 渠道详情页用的列表接口。
	rr = adminPost(t, srv, http.MethodGet, "/api/v1/admin/channels/"+uitoa(ch.ID)+"/prices", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("按渠道列价格状态码 = %d；want 200（body=%s）", rr.Code, rr.Body.String())
	}
	var listed struct {
		Data  []map[string]any `json:"data"`
		Total int64            `json:"total"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &listed); err != nil {
		t.Fatalf("解析列表失败: %v", err)
	}
	if listed.Total < 1 || len(listed.Data) < 1 {
		t.Fatalf("列表应至少 1 条，实际 total=%d len=%d", listed.Total, len(listed.Data))
	}

	// 删除 → 404 之后再查不到。
	rr = adminPost(t, srv, http.MethodDelete, "/api/v1/admin/channel-prices/"+uitoa(created.ID), "")
	if rr.Code != http.StatusNoContent {
		t.Fatalf("删除状态码 = %d；want 204（body=%s）", rr.Code, rr.Body.String())
	}
	if _, err := st.ChannelPrices().Get(context.Background(), ch.ID, "gpt-4o-mini", "default", nowUTC()); err == nil {
		t.Fatalf("删除后不应再查到渠道价")
	}
}

// TestChannelPriceRejectsUnboundGroup 分组不在渠道上 → 400，避免产生永远不命中的死数据。
func TestChannelPriceRejectsUnboundGroup(t *testing.T) {
	srv, _, ch := channelPriceTestServer(t)
	// 找一个该渠道没有的分组（种子里的 vip 未必在渠道上；若在，就用 svip）。
	unbound := "vip"
	for _, g := range ch.GroupNames {
		if g == unbound {
			unbound = "svip"
		}
	}
	body := `{"channel_id":` + uitoa(ch.ID) + `,"model_slug":"gpt-4o-mini","group":"` + unbound + `","price_input":1,"price_output":1}`
	rr := adminPost(t, srv, http.MethodPost, "/api/v1/admin/channel-prices", body)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("状态码 = %d；want 400（未绑定分组应拒绝，body=%s）", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), unbound) {
		t.Fatalf("错误信息应指明具体分组 %q，body=%s", unbound, rr.Body.String())
	}
}

// TestChannelPriceRejectsUnknownModelAndGroup 模型或分组不存在 → 400。
func TestChannelPriceRejectsUnknownModelAndGroup(t *testing.T) {
	srv, _, ch := channelPriceTestServer(t)
	cases := []struct {
		name string
		body string
	}{
		{"未知模型", `{"channel_id":` + uitoa(ch.ID) + `,"model_slug":"no-such-model","group":"default","price_input":1}`},
		{"未知分组", `{"channel_id":` + uitoa(ch.ID) + `,"model_slug":"gpt-4o-mini","group":"no-such-group","price_input":1}`},
		{"负价格", `{"channel_id":` + uitoa(ch.ID) + `,"model_slug":"gpt-4o-mini","group":"default","price_input":-1}`},
		{"缺少渠道", `{"model_slug":"gpt-4o-mini","group":"default","price_input":1}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := adminPost(t, srv, http.MethodPost, "/api/v1/admin/channel-prices", tc.body)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("状态码 = %d；want 400（body=%s）", rr.Code, rr.Body.String())
			}
		})
	}
}

// TestChannelPriceUnauthenticated 未登录 → 401（不能靠「没配仓储」蒙混过去）。
func TestChannelPriceUnauthenticated(t *testing.T) {
	srv, _, _ := channelPriceTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/channel-prices", nil)
	rr := httptest.NewRecorder()
	srv.Router().ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("状态码 = %d；want 401", rr.Code)
	}
}

// TestChannelHasGroup 绑定判定的边界：空列表视为 default，大小写不敏感。
func TestChannelHasGroup(t *testing.T) {
	cases := []struct {
		groups []string
		group  string
		want   bool
	}{
		{nil, "default", true},
		{nil, "vip", false},
		{[]string{"default", "vip"}, "VIP", true},
		{[]string{"default", "vip"}, "svip", false},
		{[]string{" default "}, "default", true},
	}
	for _, tc := range cases {
		if got := channelHasGroup(tc.groups, tc.group); got != tc.want {
			t.Fatalf("channelHasGroup(%v, %q) = %v；want %v", tc.groups, tc.group, got, tc.want)
		}
	}
}

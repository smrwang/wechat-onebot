package onebot

// HTTP API：GET/POST 双支持，JSON / urlencoded / query 三种参数形态，access_token 鉴权。
// 规范参考 OneBot v11：POST /<action>，响应 {status,retcode,data}；HTTP 状态码始终 200（除非鉴权失败）。

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// ServeHTTP 实现 HTTP API 入口。
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	action := strings.TrimPrefix(r.URL.Path, "/")
	if action == "" || action == "health" {
		s.handleHealth(w, r)
		return
	}
	// 反向 WS 不需要走这里（我们是客户端），但保留 /onebot/v11/* 形式的兼容路径
	action = strings.TrimPrefix(action, "onebot/v11/")
	if action == "ws" {
		http.Error(w, "this implementation uses reverse websocket (client mode)", http.StatusNotFound)
		return
	}

	if !s.authorized(r) {
		// 鉴权失败：OneBot 未强制规定状态码，这里用 401 以便排障（并在 body 里给出结构化信息）
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(Fail(RetNotLogin, "unauthorized: bad or missing access_token"))
		return
	}

	params, err := parseParams(r)
	if err != nil {
		// 连参数都没解析出来，echo 也无从谈起——但仍要给一个结构化的 100 响应
		writeJSON(w, http.StatusOK, Fail(RetBadParam, err.Error()))
		return
	}
	// echo 必须原样回传：客户端靠它把 HTTP 响应和请求配对（尤其批量/并发调用
	// 同一个 action 时）。参数合并后 echo 会被 Dispatch 当无参动作的冗余键忽略，
	// 所以这里单独取一次，dispatch 完再回填。
	echo, hasEcho := params["echo"]
	resp := s.Dispatch(action, params).WithEcho(echo, hasEcho)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	st := s.Status()
	code := http.StatusOK
	if !st.Good {
		code = http.StatusServiceUnavailable
	}
	writeJSON(w, code, map[string]any{
		"ok":      st.Good,
		"online":  st.Online,
		"backend": st.Backend,
		"uptime":  s.Uptime(),
	})
}

// authorized 支持三种携带方式（与 OneBot 生态一致）：
//
//	Authorization: Bearer <token>
//	Authorization: Token <token>
//	?access_token=<token>
//
// 未配置 token 时（空）视为不鉴权——但本项目要求 token 必填，见 ValidateConfig。
func (s *Server) authorized(r *http.Request) bool {
	if s.cfg.AccessToken == "" {
		return true
	}
	got := ""
	if h := r.Header.Get("Authorization"); h != "" {
		if _, v, ok := strings.Cut(h, " "); ok {
			got = strings.TrimSpace(v)
		}
	}
	if got == "" {
		got = r.URL.Query().Get("access_token")
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(s.cfg.AccessToken)) == 1
}

// parseParams 合并三种参数来源：query < urlencoded < JSON（后者覆盖前者）。
func parseParams(r *http.Request) (map[string]any, error) {
	out := map[string]any{}
	for k, v := range r.URL.Query() {
		if len(v) > 0 {
			out[k] = v[0]
		}
	}
	ct := r.Header.Get("Content-Type")
	switch {
	case strings.HasPrefix(ct, "application/json"):
		body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
		if err != nil {
			return nil, err
		}
		if len(body) > 0 {
			var m map[string]any
			if err := json.Unmarshal(body, &m); err != nil {
				return nil, err
			}
			for k, v := range m {
				out[k] = v
			}
		}
	case strings.HasPrefix(ct, "application/x-www-form-urlencoded"):
		body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
		if err != nil {
			return nil, err
		}
		vals, err := url.ParseQuery(string(body))
		if err != nil {
			return nil, err
		}
		for k, v := range vals {
			if len(v) > 0 {
				out[k] = v[0]
			}
		}
	}
	return out, nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// ValidateConfig 校验协议层配置：access_token 必填（安全基线）。
func ValidateConfig(c Config) error {
	if c.AccessToken == "" {
		return errNoToken
	}
	if c.HTTPAddr == "" && len(c.WSURLs) == 0 {
		return errNoChannel
	}
	return nil
}

var (
	errNoToken   = &cfgErr{"access_token 必填（安全基线：不允许无鉴权启动）"}
	errNoChannel = &cfgErr{"至少启用一个通道：HTTPAddr 或 WSURLs"}
)

type cfgErr struct{ msg string }

func (e *cfgErr) Error() string { return e.msg }

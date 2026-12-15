package platform

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

const sessionCookie = "framemind_session"
const sessionTTL = 24 * time.Hour

type accountContextKey struct{}

func accountID(ctx context.Context) int64 {
	id, _ := ctx.Value(accountContextKey{}).(int64)
	return id
}

// 会话只存真实登录产生的身份。浏览器传来的编号只用于发现跨标签页切换。
func (a *App) authenticated(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if origin := r.Header.Get("Origin"); origin != "" {
				u, err := url.Parse(origin)
				if err != nil || u.Host != r.Host || (u.Scheme != "http" && u.Scheme != "https") {
					reply(w, http.StatusForbidden, "请求来源不匹配")
					return
				}
			}
		}
		switch r.URL.Path {
		case "/health", "/user/login", "/user/register":
			next.ServeHTTP(w, r)
			return
		}
		cookie, err := r.Cookie(sessionCookie)
		if err != nil || !uploadIDPattern.MatchString(cookie.Value) {
			reply(w, http.StatusUnauthorized, "请重新登录")
			return
		}
		id, err := a.redis.Get(r.Context(), "session:"+cookie.Value).Int64()
		if errors.Is(err, redis.Nil) || (err == nil && id <= 0) {
			reply(w, http.StatusUnauthorized, "会话已过期，请重新登录")
			return
		}
		if err != nil {
			fail(w, err)
			return
		}
		if expected := r.Header.Get("X-FrameMind-Account"); expected != "" && expected != strconv.FormatInt(id, 10) {
			reply(w, http.StatusUnauthorized, "登录账号已切换，请刷新页面")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), accountContextKey{}, id)))
	})
}

func (a *App) startSession(w http.ResponseWriter, r *http.Request, id int64) error {
	token := randomID()
	// 先撤销当前浏览器的旧会话，成功写入新凭据后才发送 Cookie。
	if old, err := r.Cookie(sessionCookie); err == nil && uploadIDPattern.MatchString(old.Value) {
		if err := a.redis.Del(r.Context(), "session:"+old.Value).Err(); err != nil {
			return err
		}
	}
	if err := a.redis.Set(r.Context(), "session:"+token, id, sessionTTL).Err(); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: token, Path: "/", MaxAge: int(sessionTTL.Seconds()), HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: r.TLS != nil})
	return nil
}

func (a *App) logout(w http.ResponseWriter, r *http.Request) (any, error) {
	cookie, _ := r.Cookie(sessionCookie)
	if err := a.redis.Del(r.Context(), "session:"+cookie.Value).Err(); err != nil {
		return nil, err
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: r.TLS != nil})
	return "已退出", nil
}

func (a *App) me(_ http.ResponseWriter, r *http.Request) (any, error) {
	id := accountID(r.Context())
	var username, nickname, role string
	err := a.db.QueryRowContext(r.Context(), "SELECT username,nickname,role FROM users WHERE id=?", id).Scan(&username, &nickname, &role)
	return map[string]any{"id": id, "username": username, "nickname": nickname, "role": role}, err
}

func (a *App) ownFile(ctx context.Context, id int64) (MediaFile, error) {
	return scanFile(a.db.QueryRowContext(ctx, "SELECT "+fileFields+" FROM media_files WHERE id=? AND user_id=?", id, accountID(ctx)))
}

func onlyQuery(r *http.Request, allowed ...string) error {
	for field, values := range r.URL.Query() {
		ok := false
		for _, key := range allowed {
			if field == key {
				ok = true
				break
			}
		}
		if !ok || len(values) != 1 {
			return fmt.Errorf("%w，存在未支持或重复的参数", errInvalid)
		}
	}
	return nil
}

// Package library 提供历史记录与收藏夹的网址规范化、加密存储、清理与锁定隔离。
package library

import (
	"net"
	"net/url"
	"strconv"
	"strings"
)

// sensitiveQueryKeys 收录常见凭据、令牌、签名、认证码和会话参数名（去分隔符小写匹配）。
var sensitiveQueryKeys = map[string]bool{
	"token":             true,
	"accesstoken":       true,
	"idtoken":           true,
	"refreshtoken":      true,
	"authtoken":         true,
	"sessiontoken":      true,
	"csrftoken":         true,
	"xsrftoken":         true,
	"oauthtoken":        true,
	"jwttoken":          true,
	"securitytoken":     true,
	"bearer":            true,
	"jwt":               true,
	"auth":              true,
	"authorization":     true,
	"code":              true,
	"authcode":          true,
	"authorizationcode": true,
	"oauthverifier":     true,
	"password":          true,
	"passwd":            true,
	"pwd":               true,
	"pass":              true,
	"secret":            true,
	"clientsecret":      true,
	"apikey":            true,
	"xapikey":           true,
	"key":               true,
	"privatekey":        true,
	"signingkey":        true,
	"sig":               true,
	"signature":         true,
	"xsignature":        true,
	"xamzsignature":     true,
	"xamzcredential":    true,
	"xamzsecuritytoken": true,
	"xgoogsignature":    true,
	"xgoogcredential":   true,
	"ossaccesskeyid":    true,
	"hmac":              true,
	"session":           true,
	"sessionid":         true,
	"sid":               true,
	"jsessionid":        true,
	"phpsessid":         true,
	"credential":        true,
	"credentials":       true,
	"ticket":            true,
}

// NormalizeURL 校验并规范化历史与收藏共用的网址。
// 规则：仅接受 HTTP/HTTPS，规范协议与主机大小写、去掉默认端口、空路径补为 "/"、
// 保留路径大小写与普通查询参数顺序、忽略锚点、拒绝内嵌用户名密码和含敏感参数的整条链接。
func NormalizeURL(raw string) (canonical string, reason string, ok bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.EqualFold(trimmed, "about:blank") {
		return "", "当前标签尚未打开网页", false
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", "当前网址无效", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", "仅支持 HTTP 和 HTTPS 网页", false
	}
	if u.User != nil {
		return "", "包含账号或密码的链接不可保存", false
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", "当前网址缺少主机名", false
	}
	port := u.Port()
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", "当前网址端口无效", false
		}
		if (scheme == "http" && n == 80) || (scheme == "https" && n == 443) {
			port = ""
		} else {
			port = strconv.Itoa(n)
		}
	}
	if hasSensitiveQueryParam(u.RawQuery) {
		return "", "链接包含凭据或敏感参数，不可保存", false
	}

	hostPort := host
	if port != "" {
		hostPort = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		hostPort = "[" + host + "]"
	}

	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}

	var b strings.Builder
	b.WriteString(scheme)
	b.WriteString("://")
	b.WriteString(hostPort)
	b.WriteString(path)
	if u.RawQuery != "" {
		b.WriteByte('?')
		b.WriteString(u.RawQuery)
	}
	return b.String(), "", true
}

// hasSensitiveQueryParam 先解码再忽略大小写检查每个查询参数名。
func hasSensitiveQueryParam(rawQuery string) bool {
	if rawQuery == "" {
		return false
	}
	for _, part := range strings.FieldsFunc(rawQuery, func(r rune) bool { return r == '&' || r == ';' }) {
		if part == "" {
			continue
		}
		key := part
		if idx := strings.IndexByte(part, '='); idx >= 0 {
			key = part[:idx]
		}
		if isSensitiveParamName(key) {
			return true
		}
		if decoded, err := url.QueryUnescape(key); err == nil && isSensitiveParamName(decoded) {
			return true
		}
		if decoded, err := url.PathUnescape(key); err == nil && isSensitiveParamName(decoded) {
			return true
		}
	}
	return false
}

func isSensitiveParamName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return false
	}
	if sensitiveQueryKeys[lower] {
		return true
	}
	compact := strings.NewReplacer("-", "", "_", "", ".", "").Replace(lower)
	return sensitiveQueryKeys[compact]
}

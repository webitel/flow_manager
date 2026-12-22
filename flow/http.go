package flow

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"gopkg.in/xmlpath.v2"

	"github.com/webitel/webitel-go-kit/pkg/logging/redact"
	"github.com/webitel/wlog"

	"github.com/webitel/flow_manager/app"
	"github.com/webitel/flow_manager/model"
)

const maxLoggedBody = 500 // characters

var rePathVars = regexp.MustCompile(`\$\{([^}]+)\}`)

func (r *router) httpRequest(ctx context.Context, scope *Flow, conn model.Connection, args any) (model.Response, *model.AppError) {
	var props map[string]any
	var ok bool
	var res *http.Response
	var str string
	var httpErr error
	var uri string

	if props, ok = args.(map[string]any); !ok {
		return nil, model.NewAppError("Flow.HttpRequest", "flow.app.http_request.valid.args", nil, fmt.Sprintf("bad arguments %v", args), http.StatusBadRequest)
	}
	if uri = model.StringValueFromMap("url", props, ""); uri == "" {
		return nil, model.NewAppError("Flow.HttpRequest", "flow.app.http_request.valid.args", nil, "url is required", http.StatusBadRequest)
	}
	uriEncoded := md5.Sum([]byte(uri))
	cookieVariableName := model.StringValueFromMap("exportCookie", props, "")
	cacheEnabled, _ := strconv.ParseBool(model.StringValueFromMap("cacheCookie", props, ""))
	cacheKey := fmt.Sprintf("%s.%s", uriEncoded, cookieVariableName)

	if cookieVariableName != "" && cacheEnabled {
		v, err := r.fm.CacheGetValue(ctx, string(app.Memory), conn.DomainId(), cacheKey)
		if err == nil {
			_, err = conn.Set(context.Background(), model.Variables{
				cookieVariableName: v,
			})
			if err != nil {
				return nil, err
			}
			wlog.Debug("http: found cookie cache entry, setting cache value")
			return model.CallResponseOK, nil
		}
	}
	req, err := r.buildRequest(conn, scope, props)
	if err != nil {
		return nil, err
	}

	client := buildHttpClient(props)

	res, httpErr = client.Do(req)
	if httpErr != nil {
		return nil, model.NewAppError("Flow.HttpRequest", "flow.app.http_request.valid.args", nil, httpErr.Error(), http.StatusBadRequest)
	}
	defer res.Body.Close()

	if str := model.StringValueFromMap("responseCode", props, ""); str != "" {
		// TODO
		conn.Set(context.Background(), model.Variables{
			str: strconv.Itoa(res.StatusCode),
		})
	}

	if cookieVariableName != "" {
		if _, ok = res.Header["Set-Cookie"]; ok {
			cookie := strings.Join(res.Header["Set-Cookie"], ";")
			_, err = conn.Set(context.Background(), model.Variables{
				cookieVariableName: cookie, // TODO internal variables ?
			})
			if err != nil {
				return nil, err
			}
			if cacheEnabled {
				var cookieExpiresAfter int64
				for _, v := range res.Cookies() {
					expiresAfter := v.Expires.Unix() - time.Now().Unix() - int64(time.Hour.Seconds())
					if expiresAfter > 0 { // get minimal but not lower than 0 value
						if cookieExpiresAfter == 0 || expiresAfter < cookieExpiresAfter {
							cookieExpiresAfter = expiresAfter
						}
					}
				}
				err := r.fm.CacheSetValue(ctx, string(app.Memory), conn.DomainId(), cacheKey, cookie, cookieExpiresAfter)
				if err != nil {
					return nil, err
				}
			}
		}
	}

	if res.ContentLength == 0 {
		return model.CallResponseOK, nil
	}

	if str = model.StringValueFromMap("parser", props, ""); str == "" {
		str = res.Header.Get("content-type")
	}

	var exp map[string]any
	if exp, ok = props["exportVariables"].(map[string]any); ok {
		return parseHttpResponse(conn, res.StatusCode, str, res.Body, exp)
	}

	return model.CallResponseOK, nil
}

func buildHttpClient(props map[string]any) *http.Client {
	client := &http.Client{
		Timeout: time.Duration(model.IntValueFromMap("timeout", props, 1000)) * time.Millisecond,
	}

	skipVerify := model.StringValueFromMap("insecureSkipVerify", props, "") == "true"
	renegotiation := model.StringValueFromMap("renegotiation", props, "")

	if skipVerify || renegotiation != "" {
		t := &tls.Config{
			InsecureSkipVerify: skipVerify,
		}

		switch renegotiation {
		case "renegotiateNever":
			t.Renegotiation = tls.RenegotiateNever
		case "renegotiateOnceAsClient":
			t.Renegotiation = tls.RenegotiateOnceAsClient
		case "renegotiateFreelyAsClient":
			t.Renegotiation = tls.RenegotiateFreelyAsClient
		}

		// Clone the default transport instead of building a bare one: the
		// clone inherits the proxy manager hook and the default dial/HTTP2
		// tunables, which a bare &http.Transport{} would silently drop.
		transport, ok := http.DefaultTransport.(*http.Transport)
		if ok {
			transport = transport.Clone()
		} else {
			transport = &http.Transport{}
		}
		transport.TLSClientConfig = t

		client.Transport = transport
	}

	return client
}

func (r *router) buildRequest(c model.Connection, scope *Flow, props map[string]any) (*http.Request, *model.AppError) {
	var ok bool
	var rawUrl string
	var err error
	var urlParam *url.URL
	var str, k, method string
	var v any
	var body []byte
	var req *http.Request
	headers := make(map[string]string)

	if rawUrl = model.StringValueFromMap("url", props, ""); rawUrl == "" {
		return nil, model.NewAppError("Flow.HttpRequest", "flow.app.http_request.valid.args", nil, "url is required", http.StatusBadRequest)
	}

	rawUrl = strings.Trim(rawUrl, " ")

	if m, ok := props["path"].(map[string]any); ok {
		vars := make(map[string]string, len(m))
		for k, v = range m {
			vars[k] = r.parseMapValue(c, v)
		}
		rawUrl = rawSubstitute(rawUrl, vars)
		rawUrl = c.ParseText(rawUrl)
		urlParam, err = url.Parse(rawUrl)
		if err != nil {
			return nil, model.NewAppError("Flow.HttpRequest", "flow.app.http_request.parse_path.args", nil, err.Error(), http.StatusBadRequest)
		}

		if len(urlParam.RawQuery) != 0 {
			q, _ := url.ParseQuery(urlParam.RawQuery)
			if q != nil {
				urlParam.RawQuery = encode(q)
			}
		}

	} else {
		urlParam, err = url.Parse(c.ParseText(rawUrl))
		if err != nil {
			return nil, model.NewAppError("Flow.HttpRequest", "flow.app.http_request.err.args", nil, err.Error(), http.StatusBadRequest)
		}
	}

	if _, ok = props["headers"]; ok {
		appErr := scope.Decode(props["headers"], headers)
		if appErr != nil {
			c.Log().Error("failed to decode headers: %v", wlog.Err(appErr))
		}
	}

	headers["content-type"] = contentTypeFromHeaders(headers)

	if _, ok = props["data"]; ok {
		if strings.Contains(headers["content-type"], "text/xml") || strings.Contains(headers["content-type"], "application/soap+xml") {
			switch props["data"].(type) {
			case string:
				body = []byte(c.ParseText(model.StringValueFromMap("data", props, "")))
			}
		} else if strings.HasPrefix(headers["content-type"], "application/x-www-form-urlencoded") {
			str = ""
			urlEncodeData := url.Values{}
			switch props["data"].(type) {
			case map[string]any:
				for k, v = range props["data"].(map[string]any) {
					urlEncodeData.Set(k, r.parseMapValue(c, v))
				}
				str = urlEncodeData.Encode()
			case string:
				str = props["data"].(string)
			}
			body = []byte(str)
		} else {
			// JSON default
			switch pd := props["data"].(type) {
			case string:
				body = []byte(c.ParseText(pd)) // TODO WTEL-4905 bug parse nested object
			default:
				if body, err = json.Marshal(props["data"]); err == nil {
					body = []byte(
						model.ParseTextWithConfig(
							c,
							string(body),
							model.ParseOptionsConfig{
								ParseOptions: []model.ParseOption{model.ParseOptionJson},
								TextParsers:  []model.TextParser{scope.parseGlobalVariables},
							},
						),
					)
				}
			}

			if err != nil {
				return nil, model.NewAppError("Flow.HttpRequest", "flow.app.http_request.valid.args", nil, err.Error(), http.StatusBadRequest)
			}
		}
	}

	method = strings.ToUpper(model.StringValueFromMap("method", props, "POST"))

	req, err = http.NewRequest(method, urlParam.String(), bytes.NewBuffer(body))
	if err != nil {
		return nil, model.NewAppError("Flow.HttpRequest", "flow.app.http_request.valid.args", nil, err.Error(), http.StatusBadRequest)
	}

	for k, str = range headers {
		req.Header.Set(k, str)
	}
	return req, nil
}

func parseHttpResponse(c model.Connection, status int, contentType string, response io.ReadCloser, exportVariables map[string]any) (model.Response, *model.AppError) {
	var err error
	var body []byte

	if strings.Contains(contentType, "application/json") {
		if len(exportVariables) > 0 {
			body, err = io.ReadAll(response)
			if err != nil {
				return nil, model.NewAppError("Flow.HttpRequest", "flow.app.http_request.parse.err", nil, err.Error(), http.StatusBadRequest)
			}

			vars := model.Variables{}
			for k := range exportVariables {
				// TODO DEV-4908
				r := gjson.GetBytes(body, model.StringValueFromMap(k, exportVariables, ""))
				if r.Type == gjson.JSON {
					dst := &bytes.Buffer{}
					err = json.Compact(dst, []byte(r.Raw))
					if err != nil {
						return model.CallResponseError, model.NewAppError("Flow.HttpRequest", "flow.app.http_request.json.err",
							nil, err.Error(), http.StatusBadRequest)
					}
					vars[k] = dst.String()
				} else {
					vars[k] = r.String()
				}
			}
			if _, err := c.Set(context.Background(), vars); err != nil {
				return model.CallResponseError, err
			}
		}
	} else if strings.Contains(contentType, "text/xml") {
		var xml *xmlpath.Node
		var path *xmlpath.Path

		if len(exportVariables) < 1 {
			return model.CallResponseOK, nil
		}

		xml, err = xmlpath.Parse(response)
		if err != nil {
			return nil, model.NewAppError("Flow.HttpRequest", "flow.app.http_request.parse.err", nil, err.Error(), http.StatusBadRequest)
		}

		for k := range exportVariables {
			path, err = xmlpath.Compile(model.StringValueFromMap(k, exportVariables, ""))
			if err != nil {
				continue
			}

			if str, ok := path.String(xml); ok {
				if _, err := c.Set(context.Background(), model.Variables{
					k: str,
				}); err != nil {
					return nil, err
				}
			}
		}

	} else {
		body, err = io.ReadAll(response)
		if err != nil {
			return model.CallResponseError, model.NewAppError("Flow.HttpRequest", "flow.app.http_request.parse.err", nil, err.Error(), http.StatusBadRequest)
		}

		text := []rune(redact.String(string(body)))
		c.Log().Error("unsupported response content type",
			wlog.Int("status", status),
			wlog.String("content_type", contentType),
			wlog.String("body", string(text[:min(len(text), maxLoggedBody)])),
		)
		return model.CallResponseError, model.NewAppError("Flow.HttpRequest", "flow.app.http_request.parse.err",
			nil, "no support parse content-type "+contentType, http.StatusBadRequest)
	}

	return model.CallResponseOK, nil
}

func (r *router) parseMapValue(c model.Connection, v any) (str string) {
	str = model.InterfaceToString(v)
	if strings.HasSuffix(str, "}") {
		if strings.HasPrefix(str, "$${") {
			str = r.GlobalVariable(c.DomainId(), str[3:len(str)-1])
		} else if strings.HasPrefix(str, "${") {
			str, _ = c.Get(str[2 : len(str)-1])
		}
	}
	return str
}

func encodeURIComponent(str string) string {
	r := url.QueryEscape(str)
	r = strings.ReplaceAll(r, "+", "%20")
	return r
}

func rawSubstitute(template string, vars map[string]string) string {
	return rePathVars.ReplaceAllStringFunc(template, func(match string) string {
		name := match[2 : len(match)-1]
		if val, ok := vars[name]; ok {
			return val
		}
		return match // parse global
	})
}

func contentTypeFromHeaders(headers map[string]string) string {
	for k, v := range headers {
		if strings.EqualFold(k, "content-type") {
			return v
		}
	}

	return "application/json"
}

func encode(v url.Values) string {
	if len(v) == 0 {
		return ""
	}
	var buf strings.Builder
	for _, k := range slices.Sorted(maps.Keys(v)) {
		vs := v[k]
		keyEscaped := encodeURIComponent(k)
		for _, v := range vs {
			if buf.Len() > 0 {
				buf.WriteByte('&')
			}
			buf.WriteString(keyEscaped)
			buf.WriteByte('=')
			buf.WriteString(encodeURIComponent(v))
		}
	}
	return buf.String()
}

type CookieCacheOptions struct{}

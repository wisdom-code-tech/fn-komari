package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// cacheBustToken forces browsers to bypass stale immutable asset caches after proxy upgrades/restarts.
var cacheBustToken = fmt.Sprintf("%x", time.Now().Unix())

type Config struct {
	SocketPath    string
	GatewayPrefix string
	UpstreamURL   *url.URL
	RequireAdmin  bool
}

func normalizePrefix(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return strings.TrimRight(p, "/")
}

func loadConfig() (Config, error) {
	socketPath := strings.TrimSpace(os.Getenv("GATEWAY_SOCKET"))
	if socketPath == "" {
		appDest := strings.TrimSpace(os.Getenv("TRIM_APPDEST"))
		if appDest == "" {
			return Config{}, errors.New("GATEWAY_SOCKET or TRIM_APPDEST must be set")
		}
		socketPath = filepath.Join(appDest, "app.sock")
	}

	prefix := normalizePrefix(os.Getenv("GATEWAY_PREFIX"))
	if prefix == "" {
		prefix = "/app/fn-komari"
	}

	rawUpstream := strings.TrimSpace(os.Getenv("UPSTREAM_URL"))
	if rawUpstream == "" {
		host := strings.TrimSpace(os.Getenv("KOMARI_HOST"))
		port := strings.TrimSpace(os.Getenv("KOMARI_PORT"))
		if port == "" {
			port = "25774"
		}
		if host == "" || host == "0.0.0.0" || host == "::" || host == "[::]" {
			host = "127.0.0.1"
		}
		rawUpstream = "http://" + net.JoinHostPort(host, port)
	}
	upstreamURL, err := url.Parse(rawUpstream)
	if err != nil {
		return Config{}, fmt.Errorf("invalid UPSTREAM_URL %q: %w", rawUpstream, err)
	}
	if upstreamURL.Scheme == "" || upstreamURL.Host == "" {
		return Config{}, fmt.Errorf("UPSTREAM_URL %q must include scheme and host", rawUpstream)
	}

	requireAdmin := true
	if v := strings.TrimSpace(os.Getenv("REQUIRE_ADMIN")); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			requireAdmin = b
		}
	}

	return Config{
		SocketPath:    socketPath,
		GatewayPrefix: prefix,
		UpstreamURL:   upstreamURL,
		RequireAdmin:  requireAdmin,
	}, nil
}

// buildShimScript returns a compact script injected at the start of <head>
// so Komari's SPA (built with base "/") works seamlessly under the fnOS
// unified gateway subpath inside an iframe without altering upstream binaries.
func buildShimScript(prefix string) string {
	return `<script data-fn-komari-shim="1">(function(){` +
		`var P=` + strconv.Quote(prefix) + `;` +
		`if(!P||window.__FN_KOMARI_SHIM__)return;` +
		`window.__FN_KOMARI_SHIM__=true;` +
		`window.__FN_GATEWAY_PREFIX__=P;` +
		`window.TURBOPACK_CHUNK_BASE_PATH=P+"/_next/";` +
		`function strip(p){` +
		`if(typeof p!=="string")return p;` +
		`if(p===P)return "/";` +
		`if(p.indexOf(P+"/")===0)return p.slice(P.length);` +
		`return p;` +
		`}` +
		`function add(u){` +
		`if(typeof u!=="string"||!u)return u;` +
		`if(u===P||u.indexOf(P+"/")===0||u.indexOf(P+"?")===0||u.indexOf(P+"#")===0)return u;` +
		`if(u.charAt(0)==="/"&&u.charAt(1)!=="/")return P+u;` +
		`try{` +
		`if(/^(https?|wss?):\/\//i.test(u)){` +
		`var parsed=new URL(u,window.location.href);` +
		`if(parsed.host===window.location.host&&parsed.pathname.indexOf(P+"/")!==0&&parsed.pathname!==P){` +
		`parsed.pathname=P+parsed.pathname;` +
		`return parsed.toString();` +
		`}` +
		`}` +
		`}catch(e){}` +
		`return u;` +
		`}` +
		`function addSrcset(ss){` +
		`if(typeof ss!=="string"||!ss)return ss;` +
		`return ss.replace(/(^|,\s*)(\/[^\s,]+)/g,function(m,lead,u){return u.charAt(1)==="/"?m:(lead+add(u));});` +
		`}` +
		`window.__FN_STRIP__=strip;` +
		`window.__FN_ADD__=add;` +
		`var origFetch=window.fetch;` +
		`if(origFetch){` +
		`window.fetch=function(input,init){` +
		`if(typeof input==="string"){input=add(input);}` +
		`else if(input instanceof URL){input=add(input.toString());}` +
		`else if(typeof Request!=="undefined"&&input instanceof Request){` +
		`var nu=add(input.url);` +
		`if(nu!==input.url){input=new Request(nu,input);}` +
		`}` +
		`return origFetch.call(this,input,init);` +
		`};` +
		`}` +
		`var origOpen=XMLHttpRequest.prototype.open;` +
		`XMLHttpRequest.prototype.open=function(method,u){` +
		`var args=Array.prototype.slice.call(arguments);` +
		`args[1]=(u instanceof URL)?add(u.toString()):add(u);` +
		`return origOpen.apply(this,args);` +
		`};` +
		`if(window.WebSocket){` +
		`var OrigWS=window.WebSocket;` +
		`var WrappedWS=function(u,protocols){` +
		`var nu=add((u instanceof URL)?u.toString():u);` +
		`return arguments.length>1?new OrigWS(nu,protocols):new OrigWS(nu);` +
		`};` +
		`if(Object.setPrototypeOf){Object.setPrototypeOf(WrappedWS,OrigWS);}` +
		`WrappedWS.prototype=OrigWS.prototype;` +
		`WrappedWS.CONNECTING=OrigWS.CONNECTING;` +
		`WrappedWS.OPEN=OrigWS.OPEN;` +
		`WrappedWS.CLOSING=OrigWS.CLOSING;` +
		`WrappedWS.CLOSED=OrigWS.CLOSED;` +
		`window.WebSocket=WrappedWS;` +
		`}` +
		`if(window.EventSource){` +
		`var OrigES=window.EventSource;` +
		`var WrappedES=function(u,cfg){` +
		`var nu=add((u instanceof URL)?u.toString():u);` +
		`return arguments.length>1?new OrigES(nu,cfg):new OrigES(nu);` +
		`};` +
		`if(Object.setPrototypeOf){Object.setPrototypeOf(WrappedES,OrigES);}` +
		`WrappedES.prototype=OrigES.prototype;` +
		`window.EventSource=WrappedES;` +
		`}` +
		`var origPush=history.pushState;` +
		`history.pushState=function(state,title,u){` +
		`if(typeof u==="string"){u=add(u);}` +
		`else if(typeof URL!=="undefined"&&u instanceof URL){u=add(u.toString());}` +
		`return origPush.call(this,state,title,u);` +
		`};` +
		`var origReplace=history.replaceState;` +
		`history.replaceState=function(state,title,u){` +
		`if(typeof u==="string"){u=add(u);}` +
		`else if(typeof URL!=="undefined"&&u instanceof URL){u=add(u.toString());}` +
		`return origReplace.call(this,state,title,u);` +
		`};` +
		`if(navigator.serviceWorker&&navigator.serviceWorker.register){` +
		`var origSW=navigator.serviceWorker.register.bind(navigator.serviceWorker);` +
		`navigator.serviceWorker.register=function(scriptURL,options){` +
		`var su=add((scriptURL instanceof URL)?scriptURL.toString():scriptURL);` +
		`var opts=options?Object.assign({},options):{};` +
		`opts.scope=typeof opts.scope==="string"?add(opts.scope):(P+"/");` +
		`return origSW(su,opts);` +
		`};` +
		`}` +
		`var origSetAttr=Element.prototype.setAttribute;` +
		`Element.prototype.setAttribute=function(name,value){` +
		`if(typeof value==="string"){` +
		`var tag=this.tagName;` +
		`if(/^(href|src|action|poster)$/i.test(name)){` +
		`if(tag==="LINK"||tag==="SCRIPT"||tag==="IMG"||tag==="SOURCE"||tag==="VIDEO"||tag==="AUDIO"||tag==="IFRAME"){value=add(value);}` +
		`}else if(/^(srcset|imagesrcset)$/i.test(name)){` +
		`if(tag==="LINK"||tag==="IMG"||tag==="SOURCE"){value=addSrcset(value);}` +
		`}` +
		`}` +
		`return origSetAttr.call(this,name,value);` +
		`};` +
		`function patchURLProp(proto,prop,fn){` +
		`if(!proto)return;` +
		`var d=Object.getOwnPropertyDescriptor(proto,prop);` +
		`if(!d||!d.set)return;` +
		`Object.defineProperty(proto,prop,{configurable:true,enumerable:d.enumerable,get:d.get,set:function(v){return d.set.call(this,typeof v==="string"?(fn||add)(v):v);}});` +
		`}` +
		`patchURLProp(typeof HTMLLinkElement!=="undefined"&&HTMLLinkElement.prototype,"href");` +
		`patchURLProp(typeof HTMLLinkElement!=="undefined"&&HTMLLinkElement.prototype,"imageSrcset",addSrcset);` +
		`patchURLProp(typeof HTMLScriptElement!=="undefined"&&HTMLScriptElement.prototype,"src");` +
		`patchURLProp(typeof HTMLImageElement!=="undefined"&&HTMLImageElement.prototype,"src");` +
		`patchURLProp(typeof HTMLImageElement!=="undefined"&&HTMLImageElement.prototype,"srcset",addSrcset);` +
		`patchURLProp(typeof HTMLSourceElement!=="undefined"&&HTMLSourceElement.prototype,"src");` +
		`patchURLProp(typeof HTMLSourceElement!=="undefined"&&HTMLSourceElement.prototype,"srcset",addSrcset);` +
		`if(window.open){` +
		`var origWinOpen=window.open;` +
		`window.open=function(u){` +
		`var args=Array.prototype.slice.call(arguments);` +
		`if(typeof u==="string"){args[0]=add(u);}` +
		`else if(typeof URL!=="undefined"&&u instanceof URL){args[0]=add(u.toString());}` +
		`return origWinOpen.apply(this,args);` +
		`};` +
		`}` +
		`try{` +
		`var cd=Object.getOwnPropertyDescriptor(Document.prototype,"cookie")||Object.getOwnPropertyDescriptor(HTMLDocument.prototype,"cookie");` +
		`if(cd&&cd.set&&cd.get){` +
		`Object.defineProperty(document,"cookie",{configurable:true,enumerable:true,get:function(){return cd.get.call(document);},set:function(v){` +
		`if(typeof v==="string"){v=v.replace(/;\s*path=\/(?=\s*(?:;|$))/i,"; path="+P+"/");}` +
		`return cd.set.call(document,v);` +
		`}});` +
		`}` +
		`}catch(e){}` +
		`function findRootRelAnchor(e){` +
		`var a=e.target&&e.target.closest?e.target.closest("a[href]"):null;` +
		`if(!a)return null;` +
		`var raw=a.getAttribute("href");` +
		`if(!raw||raw.charAt(0)!=="/"||raw.charAt(1)==="/"||raw===P||raw.indexOf(P+"/")===0)return null;` +
		`return{a:a,raw:raw};` +
		`}` +
		`window.addEventListener("contextmenu",function(e){` +
		`var m=findRootRelAnchor(e);` +
		`if(m){m.a.setAttribute("href",add(m.raw));}` +
		`});` +
		`window.addEventListener("auxclick",function(e){` +
		`var m=findRootRelAnchor(e);` +
		`if(m){m.a.setAttribute("href",add(m.raw));}` +
		`});` +
		`window.addEventListener("click",function(e){` +
		`var m=findRootRelAnchor(e);` +
		`if(!m)return;` +
		`var a=m.a,raw=m.raw;` +
		`if((a.target&&a.target!=="_self")||a.hasAttribute("download")||e.metaKey||e.ctrlKey||e.shiftKey||e.altKey||e.button===1){` +
		`a.setAttribute("href",add(raw));` +
		`return;` +
		`}` +
		`if(!e.defaultPrevented&&e.button===0){` +
		`e.preventDefault();` +
		`window.location.assign(add(raw));` +
		`}` +
		`});` +
		`})();</script>`
}

var (
	htmlAttrRe       = regexp.MustCompile(`(?i)(\b(?:src|href|action|poster|data-src)\s*=\s*)(["'])(/[^"'\\]*)`)
	htmlSrcsetRe     = regexp.MustCompile(`(?i)(\b(?:srcset|imagesrcset)\s*=\s*)(["'])([^"']*)(["'])`)
	htmlSrcsetItemRe = regexp.MustCompile(`(^|,\s*)(/[^\s,]+)`)
	headOpenRe       = regexp.MustCompile(`(?i)<head(?:\s[^>]*)?>`)
	jsRootPathRe     = regexp.MustCompile(`(["'\x60])(/(?:_next/(?:static|image|data)/|assets|api|themes|images|img|static|fonts|locales|icons|favicon|manifest\.json|manifest\.webmanifest|robots\.txt|sw\.js)[^"'\x60\s)]*)`)
	jsHostPathRe     = regexp.MustCompile(`(\$\{(?:window\.)?location\.(?:host|origin)\})(/(?:api|themes|assets|_next)/[^"'\x60\s)]*)`)
	jsTurbopackRe    = regexp.MustCompile(`(TURBOPACK_CHUNK_BASE_PATH\s*\?\s*TURBOPACK_CHUNK_BASE_PATH\s*:\s*["'])/_next/(["'])`)
	jsWebpackBaseRe  = regexp.MustCompile(`(\b[A-Za-z_$][\w$]*\.p\s*=\s*["'])/_next/(["'])`)
	jsVitePreloadRe  = regexp.MustCompile(`(\breturn\s*)(["'])/(["']\s*\+\s*)([A-Za-z_$][\w$]*)([},;)\s])`)
	jsModuleBustRe   = regexp.MustCompile(`(\b(?:from|import)\s*\(?\s*)(["'])(\.\.?/[^"'?\s]+\.m?js)(["'])`)
	jsAssetBaseRe    = regexp.MustCompile(`(\b(?:const|let|var)\s+[A-Za-z_$][\w$]*\s*=\s*)(["'])/(["']\s*;\s*return\s*\x60\$\{)`)
	jsRRDestructRe   = regexp.MustCompile(`(\{pathname:([A-Za-z_$][\w$]*),search:[A-Za-z_$][\w$]*,hash:[A-Za-z_$][\w$]*\}=[A-Za-z_$][\w$]*\|\|[A-Za-z_$][\w$]*\.location);`)
	cssURLRe         = regexp.MustCompile(`(?i)(url\(\s*["']?)(/[^"')]+)`)
	cspFrameAncRe    = regexp.MustCompile(`(?i)(^|;\s*)frame-ancestors[^;]*`)
	cookiePathRe     = regexp.MustCompile(`(?i)(;\s*Path=)([^;]*)`)
	cookieDomainRe   = regexp.MustCompile(`(?i);\s*Domain=[^;]*`)
)

func rewriteHTML(body []byte, prefix string) []byte {
	if prefix == "" {
		return body
	}
	// Rewrite root-relative HTML attributes and append cache-bust param on local Vite /assets/
	// (Note: never append ?fnk= to Next.js /_next/ chunks because Turbopack keys chunk promises by exact src URL).
	out := htmlAttrRe.ReplaceAllFunc(body, func(match []byte) []byte {
		sub := htmlAttrRe.FindSubmatch(match)
		if len(sub) != 4 {
			return match
		}
		attr, quote, val := sub[1], sub[2], string(sub[3])
		if strings.HasPrefix(val, "//") {
			return match
		}
		rewritten := val
		if val != prefix && !strings.HasPrefix(val, prefix+"/") {
			rewritten = prefix + val
		}
		if strings.HasPrefix(rewritten, prefix+"/assets/") && !strings.Contains(rewritten, "fnk=") {
			if strings.Contains(rewritten, "?") {
				rewritten += "&fnk=" + cacheBustToken
			} else {
				rewritten += "?fnk=" + cacheBustToken
			}
		}
		var b bytes.Buffer
		b.Write(attr)
		b.Write(quote)
		b.WriteString(rewritten)
		return b.Bytes()
	})

	// Rewrite srcset / imagesrcset root-relative URLs (e.g. Next.js <Image>).
	out = htmlSrcsetRe.ReplaceAllFunc(out, func(match []byte) []byte {
		sub := htmlSrcsetRe.FindSubmatch(match)
		if len(sub) != 5 {
			return match
		}
		attr, openQ, val, closeQ := sub[1], sub[2], sub[3], sub[4]
		rewrittenVal := htmlSrcsetItemRe.ReplaceAllFunc(val, func(item []byte) []byte {
			parts := htmlSrcsetItemRe.FindSubmatch(item)
			if len(parts) != 3 {
				return item
			}
			lead, u := parts[1], string(parts[2])
			if strings.HasPrefix(u, "//") || u == prefix || strings.HasPrefix(u, prefix+"/") {
				return item
			}
			var ib bytes.Buffer
			ib.Write(lead)
			ib.WriteString(prefix)
			ib.WriteString(u)
			return ib.Bytes()
		})
		var b bytes.Buffer
		b.Write(attr)
		b.Write(openQ)
		b.Write(rewrittenVal)
		b.Write(closeQ)
		return b.Bytes()
	})

	// Rewrite Next.js RSC flight / inline JSON "/_next/..." references (e.g. self.__next_f stylesheet hints)
	// so React 19 hydration matches the rewritten <head> <link rel="stylesheet" href="<prefix>/_next/..."> tags.
	out = bytes.ReplaceAll(out, []byte(`\"/_next/`), []byte(`\"`+prefix+`/_next/`))
	out = bytes.ReplaceAll(out, []byte(`"/_next/`), []byte(`"`+prefix+`/_next/`))
	out = bytes.ReplaceAll(out, []byte(`'/_next/`), []byte(`'`+prefix+`/_next/`))
	out = bytes.ReplaceAll(out, []byte(`\"/favicon.ico\"`), []byte(`\"`+prefix+`/favicon.ico\"`))

	// Rewrite inline script/style references in HTML gently.
	shim := []byte(buildShimScript(prefix))
	if loc := headOpenRe.FindIndex(out); loc != nil {
		var b bytes.Buffer
		b.Grow(len(out) + len(shim))
		b.Write(out[:loc[1]])
		b.Write(shim)
		b.Write(out[loc[1]:])
		out = b.Bytes()
	} else {
		out = append(shim, out...)
	}
	return out
}

func isIdentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '$'
}

func isSpaceByte(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

// skipJSStringOrComment advances past a JS string literal, template literal, or
// line/block comment starting at index i, returning the next index (or i if none).
func skipJSStringOrComment(src []byte, i int) int {
	n := len(src)
	if i >= n {
		return i
	}
	c := src[i]
	if c == '\'' || c == '"' || c == '`' {
		quote := c
		i++
		for i < n {
			if src[i] == '\\' {
				i += 2
				continue
			}
			if quote != '`' && src[i] == '\n' {
				return i + 1
			}
			if src[i] == quote {
				return i + 1
			}
			i++
		}
		return n
	}
	if c == '/' && i+1 < n && src[i+1] == '/' {
		i += 2
		for i < n && src[i] != '\n' {
			i++
		}
		return i
	}
	if c == '/' && i+1 < n && src[i+1] == '*' {
		i += 2
		for i+1 < n && !(src[i] == '*' && src[i+1] == '/') {
			i++
		}
		if i+1 < n {
			return i + 2
		}
		return n
	}
	return i
}

// rewriteLocationMutations wraps ALL assignments to location.href = <expr> and ALL calls
// to location.assign(<expr>) / location.replace(<expr>) with (window.__FN_ADD__||String)(...),
// including dynamic expressions like `window.location.href = loggedIn ? "/admin/dashboard" : o`.
func rewriteLocationMutations(src []byte) []byte {
	if !bytes.Contains(src, []byte("location.")) {
		return src
	}
	n := len(src)
	var out bytes.Buffer
	out.Grow(n + 128)
	lastCopy := 0
	i := 0

	matchProp := func(pos int, prop string) bool {
		return pos+len(prop) <= n && string(src[pos:pos+len(prop)]) == prop &&
			(pos+len(prop) == n || !isIdentChar(src[pos+len(prop)]))
	}

	for i < n {
		if next := skipJSStringOrComment(src, i); next != i {
			i = next
			continue
		}
		if src[i] == 'l' && (i == 0 || !isIdentChar(src[i-1])) && i+9 <= n && string(src[i:i+9]) == "location." {
			propPos := i + 9
			// Case 1: location.href = <expr>
			if matchProp(propPos, "href") {
				q := propPos + 4
				for q < n && isSpaceByte(src[q]) {
					q++
				}
				// Plain assignment "=" only (not "==", "===", "=>").
				if q < n && src[q] == '=' && (q+1 >= n || (src[q+1] != '=' && src[q+1] != '>')) {
					rhsStart := q + 1
					for rhsStart < n && isSpaceByte(src[rhsStart]) {
						rhsStart++
					}
					if rhsStart < n && !bytes.HasPrefix(src[rhsStart:], []byte("(window.__FN_ADD__")) {
						depth := 0
						k := rhsStart
						for k < n {
							if next := skipJSStringOrComment(src, k); next != k {
								k = next
								continue
							}
							ch := src[k]
							if ch == '(' || ch == '[' || ch == '{' {
								depth++
							} else if ch == ')' || ch == ']' || ch == '}' {
								if depth == 0 {
									break
								}
								depth--
							} else if depth == 0 && (ch == ';' || ch == ',') {
								break
							}
							k++
						}
						if k > rhsStart {
							out.Write(src[lastCopy : q+1])
							out.WriteString("(window.__FN_ADD__||String)(")
							out.Write(src[rhsStart:k])
							out.WriteByte(')')
							lastCopy = k
							i = k
							continue
						}
					}
				}
			}

			// Case 2: location.assign(<arg>) or location.replace(<arg>)
			callLen := 0
			if matchProp(propPos, "assign") {
				callLen = 6
			} else if matchProp(propPos, "replace") {
				callLen = 7
			}
			if callLen > 0 {
				q := propPos + callLen
				for q < n && isSpaceByte(src[q]) {
					q++
				}
				if q < n && src[q] == '(' {
					argStart := q + 1
					for argStart < n && isSpaceByte(src[argStart]) {
						argStart++
					}
					if argStart < n && !bytes.HasPrefix(src[argStart:], []byte("(window.__FN_ADD__")) {
						depth := 1
						k := q + 1
						firstComma := -1
						for k < n && depth > 0 {
							if next := skipJSStringOrComment(src, k); next != k {
								k = next
								continue
							}
							ch := src[k]
							if ch == '(' || ch == '[' || ch == '{' {
								depth++
							} else if ch == ')' || ch == ']' || ch == '}' {
								depth--
								if depth == 0 {
									break
								}
							} else if depth == 1 && ch == ',' && firstComma < 0 {
								firstComma = k
							}
							k++
						}
						if depth == 0 && k > argStart {
							argEnd := k
							if firstComma > argStart {
								argEnd = firstComma
							}
							out.Write(src[lastCopy : q+1])
							out.WriteString("(window.__FN_ADD__||String)(")
							out.Write(src[argStart:argEnd])
							out.WriteByte(')')
							lastCopy = argEnd
							i = argEnd
							continue
						}
					}
				}
			}
		}
		i++
	}
	if lastCopy == 0 {
		return src
	}
	out.Write(src[lastCopy:])
	return out.Bytes()
}

// rewriteLocationPathname wraps read occurrences of [chain.]location.pathname
// with (window.__FN_STRIP__||String)(...), skipping strings, comments, member
// accesses after "." / "?." / ").", and assignment targets.
func rewriteLocationPathname(src []byte) []byte {
	const needle = "location.pathname"
	n := len(src)
	if !bytes.Contains(src, []byte(needle)) {
		return src
	}

	var out bytes.Buffer
	out.Grow(n + 128)
	lastCopy := 0
	i := 0
	for i < n {
		c := src[i]
		// Skip single/double-quoted strings (reset on unescaped newline so regex literals
		// like /["']/ cannot hide the rest of the file) and template literals.
		if c == '\'' || c == '"' || c == '`' {
			quote := c
			i++
			for i < n {
				if src[i] == '\\' {
					i += 2
					continue
				}
				if quote != '`' && src[i] == '\n' {
					i++
					break
				}
				if src[i] == quote {
					i++
					break
				}
				i++
			}
			continue
		}
		// Skip line comments.
		if c == '/' && i+1 < n && src[i+1] == '/' {
			i += 2
			for i < n && src[i] != '\n' {
				i++
			}
			continue
		}
		// Skip block comments.
		if c == '/' && i+1 < n && src[i+1] == '*' {
			i += 2
			for i+1 < n && !(src[i] == '*' && src[i+1] == '/') {
				i++
			}
			i += 2
			continue
		}

		// Match exact identifier "location.pathname".
		if c == 'l' && i+len(needle) <= n && string(src[i:i+len(needle)]) == needle {
			end := i + len(needle)
			// Must end at a non-identifier boundary.
			if end < n && isIdentChar(src[end]) {
				i++
				continue
			}

			// Walk backward to include any simple identifier.identifier prefix chain
			// (e.g. window.location.pathname, e.contentWindow.location.pathname).
			chainStart := i
			if chainStart > 0 && src[chainStart-1] == '.' {
				j := chainStart
				for j > 0 && src[j-1] == '.' {
					// Avoid breaking optional chaining "?."
					if j-2 >= 0 && src[j-2] == '?' {
						break
					}
					k := j - 1
					if k == 0 || !isIdentChar(src[k-1]) {
						break
					}
					for k > 0 && isIdentChar(src[k-1]) {
						k--
					}
					chainStart = k
					j = k
				}
			} else if chainStart > 0 && isIdentChar(src[chainStart-1]) {
				// Part of a larger identifier like "mylocation.pathname".
				i++
				continue
			}

			// Check preceding non-space byte: never insert "(" after "." (covers ".", "?.", ").") or "delete".
			p := chainStart
			for p > 0 && isSpaceByte(src[p-1]) {
				p--
			}
			if p > 0 && src[p-1] == '.' {
				i = end
				continue
			}
			if p >= 6 && string(src[p-6:p]) == "delete" && (p == 6 || !isIdentChar(src[p-7])) {
				i = end
				continue
			}

			// Check trailing non-space bytes: skip assignments and ++ / --.
			q := end
			for q < n && isSpaceByte(src[q]) {
				q++
			}
			if q < n {
				ch := src[q]
				if ch == '=' {
					next := byte(0)
					if q+1 < n {
						next = src[q+1]
					}
					if next != '=' && next != '>' {
						i = end
						continue
					}
				}
				if (ch == '+' || ch == '-' || ch == '*' || ch == '/' || ch == '%' || ch == '&' || ch == '|' || ch == '^') && q+1 < n && (src[q+1] == '=' || src[q+1] == ch) {
					if src[q+1] == '=' {
						i = end
						continue
					}
					if (ch == '+' || ch == '-') && src[q+1] == ch {
						i = end
						continue
					}
				}
				if ch == '?' && q+2 < n && src[q+1] == '?' && src[q+2] == '=' {
					i = end
					continue
				}
			}

			// Flush bytes before chainStart (avoid going backwards if we already emitted past chainStart).
			if chainStart >= lastCopy {
				out.Write(src[lastCopy:chainStart])
				out.WriteString("(window.__FN_STRIP__||String)(")
				out.Write(src[chainStart:end])
				out.WriteByte(')')
				lastCopy = end
			}
			i = end
			continue
		}
		i++
	}
	if lastCopy == 0 {
		return src
	}
	out.Write(src[lastCopy:])
	return out.Bytes()
}

func rewriteJS(body []byte, prefix string) []byte {
	if prefix == "" {
		return body
	}
	out := jsRootPathRe.ReplaceAllFunc(body, func(match []byte) []byte {
		sub := jsRootPathRe.FindSubmatch(match)
		if len(sub) != 3 {
			return match
		}
		quote, val := sub[1], string(sub[2])
		if strings.HasPrefix(val, "//") || val == prefix || strings.HasPrefix(val, prefix+"/") {
			return match
		}
		var b bytes.Buffer
		b.Write(quote)
		b.WriteString(prefix)
		b.WriteString(val)
		return b.Bytes()
	})

	// Rewrite template-literal URLs like `${window.location.host}/api/clients`.
	out = jsHostPathRe.ReplaceAllFunc(out, func(match []byte) []byte {
		sub := jsHostPathRe.FindSubmatch(match)
		if len(sub) != 3 {
			return match
		}
		hostExpr, val := sub[1], string(sub[2])
		if val == prefix || strings.HasPrefix(val, prefix+"/") {
			return match
		}
		var b bytes.Buffer
		b.Write(hostExpr)
		b.WriteString(prefix)
		b.WriteString(val)
		return b.Bytes()
	})
	// Rewrite Next.js Turbopack & Webpack chunk base path defaults ("/_next/" -> "<prefix>/_next/").
	out = jsTurbopackRe.ReplaceAll(out, []byte("${1}"+prefix+"/_next/${2}"))
	out = jsWebpackBaseRe.ReplaceAll(out, []byte("${1}"+prefix+"/_next/${2}"))

	// Rewrite Vite preload helper: return"/"+ident -> return"<prefix>/"+ident+(ident.indexOf("?")<0?"?fnk=<tok>":"")
	// so dynamically preloaded CSS/JS chunks stay aligned with the cache-busted HTML entry URL.
	out = jsVitePreloadRe.ReplaceAllFunc(out, func(match []byte) []byte {
		sub := jsVitePreloadRe.FindSubmatch(match)
		if len(sub) != 6 {
			return match
		}
		ret, quote, plus, ident, trail := sub[1], sub[2], sub[3], sub[4], sub[5]
		var b bytes.Buffer
		b.Write(ret)
		b.Write(quote)
		b.WriteString(prefix)
		b.WriteByte('/')
		b.Write(plus)
		b.Write(ident)
		// Only append ?fnk= to JS modules so Vite's m.endsWith(".css") check stays true.
		b.WriteString(`+(/\.m?js$/i.test(`)
		b.Write(ident)
		b.WriteString(`)?"?fnk=`)
		b.WriteString(cacheBustToken)
		b.WriteString(`":"")`)
		b.Write(trail)
		return b.Bytes()
	})
	// Keep all relative ES module imports on the exact same ?fnk= URL as the HTML entry
	// script so browsers never load a duplicate un-busted copy from stale immutable cache.
	out = jsModuleBustRe.ReplaceAll(out, []byte("${1}${2}${3}?fnk="+cacheBustToken+"${4}"))
	// Also append ?fnk= to any rewritten absolute module import under <prefix>/assets/*.js.
	absModRe := regexp.MustCompile(`(\b(?:from|import)\s*\(?\s*)(["'])(` + regexp.QuoteMeta(prefix) + `/assets/[^"'?\s]+\.m?js)(["'])`)
	out = absModRe.ReplaceAll(out, []byte("${1}${2}${3}?fnk="+cacheBustToken+"${4}"))
	// Rewrite chunk-assetPath base: const e="/";return`${...` -> const e="<prefix>/";return`${...`
	out = jsAssetBaseRe.ReplaceAll(out, []byte("${1}${2}"+prefix+"/${3}"))
	// Rewrite ALL location.href = <expr> and location.assign/replace(<expr>) mutations
	// (including dynamic expressions like `window.location.href = loggedIn ? "/admin/dashboard" : o`).
	out = rewriteLocationMutations(out)
	// Fix React Router createBrowserHistory destructuring:
	//   {pathname:f,search:h,hash:p}=u||r.location;
	// Without stripping here, React Router matches "/app/fn-komari/install" and renders 404.
	out = jsRRDestructRe.ReplaceAll(out, []byte("${1};${2}=(window.__FN_STRIP__||String)(${2});"))

	return rewriteLocationPathname(out)
}

func rewriteManifestJSON(body []byte, prefix string) []byte {
	var data map[string]any
	if err := json.Unmarshal(body, &data); err != nil {
		return nil
	}
	prefixPath := func(v string) string {
		if v == "" || strings.HasPrefix(v, "//") || v == prefix || strings.HasPrefix(v, prefix+"/") {
			return v
		}
		if strings.HasPrefix(v, "/") {
			return prefix + v
		}
		return v
	}
	for _, key := range []string{"start_url", "scope"} {
		if s, ok := data[key].(string); ok {
			data[key] = prefixPath(s)
		}
	}
	if _, ok := data["start_url"]; !ok {
		data["start_url"] = prefix + "/"
	}
	if _, ok := data["scope"]; !ok {
		data["scope"] = prefix + "/"
	}
	if icons, ok := data["icons"].([]any); ok {
		for _, item := range icons {
			if m, ok := item.(map[string]any); ok {
				if src, ok := m["src"].(string); ok {
					m["src"] = prefixPath(src)
				}
			}
		}
	}
	updated, err := json.Marshal(data)
	if err != nil {
		return nil
	}
	return updated
}

func defaultManifestJSON(prefix string) []byte {
	data := map[string]any{
		"name":       "Komari",
		"short_name": "Komari",
		"start_url":  prefix + "/",
		"scope":      prefix + "/",
		"display":    "standalone",
		"icons":      []any{},
	}
	b, _ := json.Marshal(data)
	return b
}

func rewriteCSS(body []byte, prefix string) []byte {
	if prefix == "" {
		return body
	}
	return cssURLRe.ReplaceAllFunc(body, func(match []byte) []byte {
		sub := cssURLRe.FindSubmatch(match)
		if len(sub) != 3 {
			return match
		}
		lead, val := sub[1], string(sub[2])
		if strings.HasPrefix(val, "//") || val == prefix || strings.HasPrefix(val, prefix+"/") {
			return match
		}
		var b bytes.Buffer
		b.Write(lead)
		b.WriteString(prefix)
		b.WriteString(val)
		return b.Bytes()
	})
}

func rewriteLocation(loc string, prefix string, upstream *url.URL) string {
	if prefix == "" || loc == "" {
		return loc
	}
	if strings.HasPrefix(loc, "/") && !strings.HasPrefix(loc, "//") {
		if loc == prefix || strings.HasPrefix(loc, prefix+"/") || strings.HasPrefix(loc, prefix+"?") {
			return loc
		}
		return prefix + loc
	}
	parsed, err := url.Parse(loc)
	if err != nil {
		return loc
	}
	if upstream != nil && strings.EqualFold(parsed.Host, upstream.Host) {
		p := parsed.Path
		if p == "" {
			p = "/"
		}
		if p != prefix && !strings.HasPrefix(p, prefix+"/") {
			parsed.Path = prefix + p
		}
		return parsed.RequestURI()
	}
	return loc
}

func rewriteSetCookie(cookie string, prefix string, upstream *url.URL) string {
	if prefix == "" {
		return cookie
	}
	out := cookie
	if upstream != nil {
		hostOnly := upstream.Hostname()
		out = cookieDomainRe.ReplaceAllStringFunc(out, func(m string) string {
			lower := strings.ToLower(m)
			if strings.Contains(lower, strings.ToLower(hostOnly)) {
				return ""
			}
			return m
		})
	}
	if cookiePathRe.MatchString(out) {
		out = cookiePathRe.ReplaceAllStringFunc(out, func(m string) string {
			sub := cookiePathRe.FindStringSubmatch(m)
			if len(sub) != 3 {
				return m
			}
			pathVal := strings.TrimSpace(sub[2])
			if pathVal == "" || pathVal == "/" {
				return sub[1] + prefix + "/"
			}
			if strings.HasPrefix(pathVal, "/") && pathVal != prefix && !strings.HasPrefix(pathVal, prefix+"/") {
				return sub[1] + prefix + pathVal
			}
			return m
		})
	} else {
		out += "; Path=" + prefix + "/"
	}
	return out
}

func relaxCSP(csp string) string {
	if csp == "" {
		return ""
	}
	updated := cspFrameAncRe.ReplaceAllString(csp, "")
	updated = strings.Trim(updated, "; ")
	return updated
}

func isWebSocketRequest(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}

func decodeMaybeGzip(resp *http.Response) ([]byte, error) {
	defer resp.Body.Close()
	if strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") {
		gr, err := gzip.NewReader(resp.Body)
		if err != nil {
			return nil, err
		}
		defer gr.Close()
		data, err := io.ReadAll(gr)
		if err != nil {
			return nil, err
		}
		resp.Header.Del("Content-Encoding")
		return data, nil
	}
	return io.ReadAll(resp.Body)
}

func writeStartingPage(w http.ResponseWriter, upstream string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = fmt.Fprintf(w, `<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta http-equiv="refresh" content="2">
<title>Komari 正在启动</title>
<style>
  body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;background:#0f172a;color:#e2e8f0}
  .card{padding:32px 36px;border-radius:16px;background:rgba(30,41,59,.92);border:1px solid rgba(148,163,184,.2);text-align:center;max-width:420px;box-shadow:0 20px 50px rgba(0,0,0,.35)}
  .spinner{width:34px;height:34px;border:3px solid rgba(56,189,248,.25);border-top-color:#38bdf8;border-radius:50%%;margin:0 auto 16px;animation:spin .9s linear infinite}
  @keyframes spin{to{transform:rotate(360deg)}}
  h1{font-size:18px;margin:0 0 8px}
  p{font-size:13px;color:#94a3b8;margin:0;line-height:1.6}
  code{color:#7dd3fc}
</style>
</head>
<body>
  <div class="card">
    <div class="spinner"></div>
    <h1>Komari 服务正在启动中…</h1>
    <p>无法连接到后端 <code>%s</code>，页面将每 2 秒自动重试。</p>
  </div>
</body>
</html>`, htmlEscape(upstream))
}

func htmlEscape(s string) string {
	r := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&quot;",
		"'", "&#39;",
	)
	return r.Replace(s)
}

func newHandler(cfg Config) http.Handler {
	proxy := httputil.NewSingleHostReverseProxy(cfg.UpstreamURL)
	proxy.Transport = &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:          128,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}

	origDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		isWS := isWebSocketRequest(req)

		// Strip gateway prefix if present.
		if cfg.GatewayPrefix != "" && strings.HasPrefix(req.URL.Path, cfg.GatewayPrefix+"/") {
			req.URL.Path = strings.TrimPrefix(req.URL.Path, cfg.GatewayPrefix)
			if req.URL.RawPath != "" && strings.HasPrefix(req.URL.RawPath, cfg.GatewayPrefix+"/") {
				req.URL.RawPath = strings.TrimPrefix(req.URL.RawPath, cfg.GatewayPrefix)
			}
		}
		if req.URL.Path == "" {
			req.URL.Path = "/"
		}

		origDirector(req)
		req.Host = cfg.UpstreamURL.Host

		// Align Host, Origin, Referer, and forwarded host/proto headers consistently with the
		// loopback upstream so Komari's cors_origin_check_enabled (CheckOrigin on POST /api/rpc2,
		// WS /api/rpc2, and WS /api/admin/client/*/terminal) never 403s due to fnOS nginx port
		// stripping ($host without :20001) or HTTPS-to-HTTP scheme mismatch.
		// Cross-site requests are already blocked upfront via Sec-Fetch-Site check.
		upstreamOrigin := cfg.UpstreamURL.Scheme + "://" + cfg.UpstreamURL.Host
		req.Header.Del("X-Forwarded-Host")
		req.Header.Del("X-Forwarded-Proto")
		req.Header.Del("Forwarded")
		if cfg.GatewayPrefix != "" {
			req.Header.Set("X-Forwarded-Prefix", cfg.GatewayPrefix)
		}
		if req.Header.Get("Origin") != "" {
			req.Header.Set("Origin", upstreamOrigin)
		}
		if ref := req.Header.Get("Referer"); ref != "" {
			if ru, err := url.Parse(ref); err == nil {
				ru.Scheme = cfg.UpstreamURL.Scheme
				ru.Host = cfg.UpstreamURL.Host
				if cfg.GatewayPrefix != "" && strings.HasPrefix(ru.Path, cfg.GatewayPrefix+"/") {
					ru.Path = strings.TrimPrefix(ru.Path, cfg.GatewayPrefix)
				}
				req.Header.Set("Referer", ru.String())
			} else {
				req.Header.Set("Referer", upstreamOrigin+"/")
			}
		}

		if isWS {
			req.Header.Set("Connection", "Upgrade")
			req.Header.Set("Upgrade", "websocket")
		} else {
			// Keep loopback responses uncompressed and avoid upstream 304 Not Modified on raw
			// file mtime/ETag so rewritten HTML/JS/CSS always reflect the running proxy version.
			req.Header.Del("Accept-Encoding")
			req.Header.Del("If-Modified-Since")
			req.Header.Del("If-None-Match")
		}
	}

	proxy.ModifyResponse = func(resp *http.Response) error {
		// Allow fnOS desktop iframe embedding.
		resp.Header.Del("X-Frame-Options")
		if csp := resp.Header.Get("Content-Security-Policy"); csp != "" {
			if relaxed := relaxCSP(csp); relaxed != "" {
				resp.Header.Set("Content-Security-Policy", relaxed)
			} else {
				resp.Header.Del("Content-Security-Policy")
			}
		}

		// Rewrite redirects to stay inside the gateway prefix.
		if loc := resp.Header.Get("Location"); loc != "" {
			resp.Header.Set("Location", rewriteLocation(loc, cfg.GatewayPrefix, cfg.UpstreamURL))
		}

		// Scope cookies cleanly under the gateway prefix.
		if cookies := resp.Header.Values("Set-Cookie"); len(cookies) > 0 {
			resp.Header.Del("Set-Cookie")
			for _, c := range cookies {
				resp.Header.Add("Set-Cookie", rewriteSetCookie(c, cfg.GatewayPrefix, cfg.UpstreamURL))
			}
		}

		if resp.Request != nil && isWebSocketRequest(resp.Request) {
			return nil
		}
		if resp.StatusCode == http.StatusSwitchingProtocols || resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusNotModified {
			return nil
		}

		reqPath := ""
		if resp.Request != nil {
			reqPath = resp.Request.URL.Path
		}
		if cfg.GatewayPrefix != "" && (reqPath == "/sw.js" || strings.HasSuffix(reqPath, "/sw.js")) {
			resp.Header.Set("Service-Worker-Allowed", cfg.GatewayPrefix+"/")
		}

		ct := strings.ToLower(resp.Header.Get("Content-Type"))

		// Fix manifest.json / manifest.webmanifest responses (including SPA HTML fallback).
		if cfg.GatewayPrefix != "" && (strings.HasSuffix(reqPath, "/manifest.json") || strings.HasSuffix(reqPath, "/manifest.webmanifest")) {
			body, err := decodeMaybeGzip(resp)
			if err != nil {
				return err
			}
			updated := rewriteManifestJSON(body, cfg.GatewayPrefix)
			if updated == nil {
				updated = defaultManifestJSON(cfg.GatewayPrefix)
				resp.StatusCode = http.StatusOK
			}
			resp.Header.Set("Content-Type", "application/manifest+json; charset=utf-8")
			resp.Header.Set("Cache-Control", "no-cache")
			resp.Body = io.NopCloser(bytes.NewReader(updated))
			resp.ContentLength = int64(len(updated))
			resp.Header.Set("Content-Length", strconv.Itoa(len(updated)))
			resp.Header.Del("ETag")
			return nil
		}

		var rewrite func([]byte, string) []byte
		switch {
		case strings.Contains(ct, "text/html"):
			rewrite = rewriteHTML
		case strings.Contains(ct, "javascript") || strings.Contains(ct, "ecmascript"):
			rewrite = rewriteJS
		case strings.Contains(ct, "text/css"):
			rewrite = rewriteCSS
		}
		if rewrite == nil {
			return nil
		}

		body, err := decodeMaybeGzip(resp)
		if err != nil {
			return err
		}
		updated := rewrite(body, cfg.GatewayPrefix)
		if cfg.GatewayPrefix != "" && strings.HasSuffix(reqPath, "/registerSW.js") {
			updated = bytes.ReplaceAll(updated, []byte(`scope: '/'`), []byte(`scope: '`+cfg.GatewayPrefix+`/'`))
			updated = bytes.ReplaceAll(updated, []byte(`scope:"/"`), []byte(`scope:"`+cfg.GatewayPrefix+`/"`))
			updated = bytes.ReplaceAll(updated, []byte(`scope:'/'`), []byte(`scope:'`+cfg.GatewayPrefix+`/'`))
		}
		// Never allow browsers to pin rewritten HTML/JS/CSS without revalidation across theme/proxy updates.
		resp.Header.Set("Cache-Control", "no-cache")
		resp.Header.Del("ETag")
		resp.Header.Del("Last-Modified")
		resp.Body = io.NopCloser(bytes.NewReader(updated))
		resp.ContentLength = int64(len(updated))
		resp.Header.Set("Content-Length", strconv.Itoa(len(updated)))
		return nil
	}

	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		log.Printf("upstream error for %s %s: %v", r.Method, r.URL.Path, err)
		accept := r.Header.Get("Accept")
		if strings.Contains(accept, "text/html") && !isWebSocketRequest(r) {
			writeStartingPage(w, cfg.UpstreamURL.String())
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = fmt.Fprintf(w, `{"error":"upstream unavailable","detail":%s}`, strconv.Quote(err.Error()))
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Respect fnOS gateway admin flag when explicitly provided as non-admin.
		if cfg.RequireAdmin {
			if isAdmin := strings.TrimSpace(r.Header.Get("X-Trim-Isadmin")); isAdmin != "" && !strings.EqualFold(isAdmin, "true") {
				http.Error(w, "Forbidden: fnOS administrator access required", http.StatusForbidden)
				return
			}
		}
		// Block genuine browser cross-site CSRF / CSWSH requests upfront via Sec-Fetch-Site.
		if strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "cross-site") {
			http.Error(w, "Forbidden: cross-site request blocked", http.StatusForbidden)
			return
		}

		// Bare gateway prefix must redirect with trailing slash so relative assets resolve properly.
		if cfg.GatewayPrefix != "" && r.URL.Path == cfg.GatewayPrefix {
			target := cfg.GatewayPrefix + "/"
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, target, http.StatusFound)
			return
		}

		// Normalize WebSocket hop-by-hop headers on the incoming request BEFORE
		// ReverseProxy.ServeHTTP inspects upgradeType(r.Header).
		if isWebSocketRequest(r) {
			r.Header.Set("Connection", "Upgrade")
			r.Header.Set("Upgrade", "websocket")
		}

		proxy.ServeHTTP(w, r)
	})
}

func main() {
	cfg, err := loadConfig()
	if err != nil {
		log.Fatalf("config error: %v", err)
	}

	if err := os.MkdirAll(filepath.Dir(cfg.SocketPath), 0o755); err != nil {
		log.Fatalf("failed to create socket dir: %v", err)
	}
	if err := os.Remove(cfg.SocketPath); err != nil && !os.IsNotExist(err) {
		log.Fatalf("failed to remove stale socket %s: %v", cfg.SocketPath, err)
	}

	ln, err := net.Listen("unix", cfg.SocketPath)
	if err != nil {
		log.Fatalf("failed to listen on unix socket %s: %v", cfg.SocketPath, err)
	}
	if err := os.Chmod(cfg.SocketPath, 0o666); err != nil {
		log.Printf("warning: chmod socket %s failed: %v", cfg.SocketPath, err)
	}

	server := &http.Server{
		Handler:           newHandler(cfg),
		ReadHeaderTimeout: 15 * time.Second,
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		sig := <-stop
		log.Printf("received %s, shutting down gateway proxy", sig)
		_ = server.Close()
		_ = os.Remove(cfg.SocketPath)
	}()

	log.Printf("komari-proxy listening on unix:%s prefix=%s upstream=%s", cfg.SocketPath, cfg.GatewayPrefix, cfg.UpstreamURL.String())
	if err := server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		_ = os.Remove(cfg.SocketPath)
		log.Fatalf("server error: %v", err)
	}
}

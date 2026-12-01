// Package router 做方法+路径分发，路径里支持 :name 片段。
package router

import (
	"strings"

	"gosvc/internal/model"
)

type route struct {
	method  string
	parts   []string
	handler model.Handler
}

// Router 是简单路由表。
type Router struct {
	routes []route
}

// New 建路由表。
func New() *Router { return &Router{} }

// Add 注册一条路由。
func (r *Router) Add(method, pattern string, h model.Handler) {
	parts := strings.Split(strings.Trim(pattern, "/"), "/")
	r.routes = append(r.routes, route{method: method, parts: parts, handler: h})
}

// Match 按路由注册顺序逐条比对，返回第一个匹配的路由并回填路径变量。
// 先注册者优先：同一层级上先注册的参数段（:name）会遮蔽后注册的静态段，
// 静态段要想生效必须注册在会与之同层冲突的参数段之前。
func (r *Router) Match(method, path string) (model.Handler, map[string]string, bool) {
	segs := strings.Split(strings.Trim(path, "/"), "/")
	for _, rt := range r.routes {
		if rt.method != method || len(rt.parts) != len(segs) {
			continue
		}
		vars := map[string]string{}
		ok := true
		for i, p := range rt.parts {
			if strings.HasPrefix(p, ":") {
				vars[strings.TrimPrefix(p, ":")] = segs[i]
				continue
			}
			if p != segs[i] {
				ok = false
				break
			}
		}
		if ok {
			return rt.handler, vars, true
		}
	}
	return nil, nil, false
}

// In-memory router testing. No browser, server, or JavaScript engine is started.
package router

import (
	"errors"

	goxrt "github.com/newoxanamerym/GoVex/pkg/runtime"
)

// RouterHarness mounts a route tree on one context and keeps the same root
// component across navigations, so layout state persists the way it does in a
// live session. The embedded Harness provides RenderedHTML, CollectedCSS,
// SetBind, Dispatch and Render. Use it serially, like a single GoVex session.
type RouterHarness struct {
	*goxrt.Harness
	ctx *goxrt.Context
}

// MountTestRouter mounts t at initialPath and renders it. Pass a JSBridge stub
// to intercept @js calls, or nil for no bridge.
//
// OnNavigate is left unset, so nav.Go and nav.Replace calls made from handlers
// run through Dispatch update the location and render the target route.
func MountTestRouter(t *Tree, initialPath string, bridge goxrt.JSBridge) (*RouterHarness, error) {
	if t == nil {
		return nil, errors.New("router tree is nil")
	}
	var ctx *goxrt.Context
	h, err := goxrt.MountTestComponent(func(c *goxrt.Context) goxrt.Component {
		ctx = c
		pathPart, queryPart := splitPathQuery(initialPath)
		c.SetLocation(pathPart, queryPart)
		return t.RootComponent(c)
	}, bridge)
	if err != nil {
		return nil, err
	}
	return &RouterHarness{Harness: h, ctx: ctx}, nil
}

// Navigate moves to target (path with optional ?query) as a push and renders.
func (h *RouterHarness) Navigate(target string) error {
	h.ctx.Navigate(target, false)
	return h.Render()
}

// Replace moves to target as a history replace and renders. Without a browser
// there is no history stack, so the rendered result matches Navigate.
func (h *RouterHarness) Replace(target string) error {
	h.ctx.Navigate(target, true)
	return h.Render()
}

// Status returns the HTTP status from the last render (200, or 404 on a miss).
func (h *RouterHarness) Status() int { return h.ctx.CurrentStatus() }

// Path returns the active path after guards and redirects have run.
func (h *RouterHarness) Path() string { return h.ctx.CurrentPath() }

// Title returns the page title set during the last render.
func (h *RouterHarness) Title() string { return h.ctx.CurrentTitle() }

// Context returns the session context, for example to set ReqCtx before a
// navigation that runs request-aware guards.
func (h *RouterHarness) Context() *goxrt.Context { return h.ctx }

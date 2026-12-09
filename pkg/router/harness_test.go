package router

import (
	"context"
	"fmt"
	"io"
	"testing"

	goxrt "github.com/newoxanamerym/GoVex/pkg/runtime"
)

type harnessAuthKey struct{}

func newHarnessTestTree(layoutMounts *int) *Tree {
	requireAuth := func(ctx context.Context) (string, bool) {
		if ok, _ := ctx.Value(harnessAuthKey{}).(bool); !ok {
			return "/login", false
		}
		return "", true
	}

	shell := LayoutEntry{
		Key: "Shell",
		Factory: func(ctx *goxrt.Context) goxrt.Component {
			*layoutMounts++
			n := *layoutMounts
			return &testViewComp{fn: func(w io.Writer) error {
				if _, err := fmt.Fprintf(w, `<shell data-mounts="%d">`, n); err != nil {
					return err
				}
				if err := NewOutlet(ctx).Render(w); err != nil {
					return err
				}
				_, err := io.WriteString(w, "</shell>")
				return err
			}}
		},
	}

	tree := NewTree()
	_ = tree.Add("/", func(ctx *goxrt.Context, nav *Nav, _ Params) (goxrt.Component, bool) {
		nav.SetTitle("Home")
		ctx.RegisterHandler("go-about", func(_ []any) { nav.Go("/about?tab=team") })
		return &testViewComp{fn: func(w io.Writer) error {
			_, err := io.WriteString(w, `<p>home</p>`)
			return err
		}}, true
	}, WithLayouts(shell))
	_ = tree.Add("/about", func(_ *goxrt.Context, nav *Nav, _ Params) (goxrt.Component, bool) {
		nav.SetTitle("About " + nav.Query("tab"))
		return &styledViewComp{
			css: ".about{margin:0}",
			fn: func(w io.Writer) error {
				_, err := io.WriteString(w, `<p>about</p>`)
				return err
			},
		}, true
	}, WithLayouts(shell))
	_ = tree.Add("/login", func(_ *goxrt.Context, nav *Nav, _ Params) (goxrt.Component, bool) {
		nav.SetTitle("Login")
		return &testViewComp{fn: func(w io.Writer) error {
			_, err := io.WriteString(w, `<p>login</p>`)
			return err
		}}, true
	}, WithLayouts(shell))
	_ = tree.Add("/admin", func(_ *goxrt.Context, nav *Nav, _ Params) (goxrt.Component, bool) {
		nav.SetTitle("Admin")
		return &testViewComp{fn: func(w io.Writer) error {
			_, err := io.WriteString(w, `<p>admin</p>`)
			return err
		}}, true
	}, WithLayouts(shell), WithGuards(requireAuth))
	tree.NotFound(func(_ *goxrt.Context, nav *Nav, _ Params) (goxrt.Component, bool) {
		nav.SetTitle("Missing")
		return &testViewComp{fn: func(w io.Writer) error {
			_, err := io.WriteString(w, `<p>404</p>`)
			return err
		}}, true
	}, shell)
	return tree
}

func TestMountTestRouterNavigationAndLayoutState(t *testing.T) {
	var mounts int
	h, err := MountTestRouter(newHarnessTestTree(&mounts), "/", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.RenderedHTML(); got != `<shell data-mounts="1"><p>home</p></shell>` {
		t.Fatalf("initial render: %s", got)
	}
	if h.Path() != "/" || h.Title() != "Home" || h.Status() != 200 {
		t.Fatalf("initial state: path=%q title=%q status=%d", h.Path(), h.Title(), h.Status())
	}

	if err := h.Navigate("/about?tab=team"); err != nil {
		t.Fatal(err)
	}
	if got := h.RenderedHTML(); got != `<shell data-mounts="1"><p>about</p></shell>` {
		t.Fatalf("expected layout to persist across navigation, got %s", got)
	}
	if h.Title() != "About team" {
		t.Fatalf("title = %q", h.Title())
	}
	if h.CollectedCSS() == "" {
		t.Fatal("expected page CSS to be collected")
	}

	if err := h.Replace("/"); err != nil {
		t.Fatal(err)
	}
	if h.Path() != "/" || mounts != 1 {
		t.Fatalf("after replace: path=%q layout mounts=%d", h.Path(), mounts)
	}
}

func TestMountTestRouterGuardRedirect(t *testing.T) {
	var mounts int
	h, err := MountTestRouter(newHarnessTestTree(&mounts), "/admin", nil)
	if err != nil {
		t.Fatal(err)
	}
	if h.Path() != "/login" || h.Title() != "Login" {
		t.Fatalf("expected guard redirect to /login, got path=%q title=%q", h.Path(), h.Title())
	}

	h.Context().ReqCtx = context.WithValue(context.Background(), harnessAuthKey{}, true)
	if err := h.Navigate("/admin"); err != nil {
		t.Fatal(err)
	}
	if h.Path() != "/admin" || h.RenderedHTML() != `<shell data-mounts="1"><p>admin</p></shell>` {
		t.Fatalf("expected authorized /admin, got path=%q html=%s", h.Path(), h.RenderedHTML())
	}
}

func TestMountTestRouterNotFoundThenRecover(t *testing.T) {
	var mounts int
	h, err := MountTestRouter(newHarnessTestTree(&mounts), "/nope", nil)
	if err != nil {
		t.Fatal(err)
	}
	if h.Status() != 404 || h.Title() != "Missing" {
		t.Fatalf("expected 404, got status=%d title=%q", h.Status(), h.Title())
	}
	if err := h.Navigate("/"); err != nil {
		t.Fatal(err)
	}
	if h.Status() != 200 {
		t.Fatalf("expected status to reset to 200, got %d", h.Status())
	}
}

func TestMountTestRouterDispatchNavigates(t *testing.T) {
	var mounts int
	h, err := MountTestRouter(newHarnessTestTree(&mounts), "/", nil)
	if err != nil {
		t.Fatal(err)
	}
	ok, err := h.Dispatch("go-about")
	if err != nil || !ok {
		t.Fatalf("dispatch: ok=%v err=%v", ok, err)
	}
	if h.Path() != "/about" || h.RenderedHTML() != `<shell data-mounts="1"><p>about</p></shell>` {
		t.Fatalf("expected nav.Go from handler to render /about, got path=%q html=%s", h.Path(), h.RenderedHTML())
	}
}

func TestMountTestRouterNilTree(t *testing.T) {
	if _, err := MountTestRouter(nil, "/", nil); err == nil {
		t.Fatal("expected an error for a nil tree")
	}
}

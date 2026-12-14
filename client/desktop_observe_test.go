package client

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func TestStrictFrameRejectsDamagedOrStaleObservations(t *testing.T) {
	t.Parallel()
	data := strictPNG(t, 320)
	badPixels := strictPNG(t, 319)
	for name, mutate := range map[string]func(*http.Response){
		"missing observation":   func(r *http.Response) { r.Header.Del(v1.DesktopObservationIDHeader) },
		"duplicate observation": func(r *http.Response) { r.Header.Add(v1.DesktopObservationIDHeader, "o2") },
		"repeated observation":  func(r *http.Response) { r.Header.Set(v1.DesktopObservationIDHeader, "o1") },
		"missing display":       func(r *http.Response) { r.Header.Del(v1.DesktopDisplayIDHeader) },
		"duplicate display":     func(r *http.Response) { r.Header.Add(v1.DesktopDisplayIDHeader, "other") },
		"wrong display":         func(r *http.Response) { r.Header.Set(v1.DesktopDisplayIDHeader, "other") },
		"region":                func(r *http.Response) { r.Header.Set(v1.DesktopRegionHeader, "malformed") },
		"width":                 func(r *http.Response) { r.Header.Set(v1.DesktopWidthHeader, "319") },
		"height":                func(r *http.Response) { r.Header.Set(v1.DesktopHeightHeader, "bad") },
		"display height":        func(r *http.Response) { r.Header.Set(v1.DesktopDisplayHeightHeader, "201") },
		"duplicate width":       func(r *http.Response) { r.Header[v1.DesktopWidthHeader] = []string{"320", "320"} },
		"bad scale":             func(r *http.Response) { r.Header.Set(v1.DesktopScaleFactorHeader, "NaN") },
		"text":                  func(r *http.Response) { r.Header.Set("Content-Type", "text/plain") },
		"partial content":       func(r *http.Response) { r.StatusCode = http.StatusPartialContent },
		"truncated after IHDR":  func(r *http.Response) { r.Body = io.NopCloser(strings.NewReader(string(data[:len(data)-1]))) },
		"concatenated frames":   func(r *http.Response) { r.Body = io.NopCloser(strings.NewReader(string(data) + string(data))) },
		"wrong PNG geometry": func(r *http.Response) {
			r.Header.Set(v1.DesktopWidthHeader, "320")
			r.Body = io.NopCloser(strings.NewReader(string(badPixels)))
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			fault := frameStep(t, "t1", "o2")
			base := fault.modify
			fault.modify = func(r *http.Response) { base(r); mutate(r) }
			h, _ := openScript(t, strictRequest("isolated"), frameStep(t, "t1", "o1"), fault)
			if _, err := h.Screenshot(ctx, "t1"); err != nil {
				t.Fatal(err)
			}
			if shot, err := h.Screenshot(ctx, "t1"); err == nil || shot.PNG != nil || shot.ObservationID != "" {
				t.Fatalf("published invalid observation %q, %v", shot.ObservationID, err)
			}
			if _, err := h.Action(ctx, strictClick()); err == nil {
				t.Fatal("previous frame survived a failed refresh")
			}
		})
	}
}

func TestStrictSharedRetainsDiscoveryGeometry(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	frame := frameStep(t, "t1", "o1")
	base := frame.modify
	frame.modify = func(r *http.Response) {
		base(r)
		r.Header.Set(v1.DesktopWidthHeader, "320")
		r.Header.Set(v1.DesktopHeightHeader, "200")
		r.Header.Set(v1.DesktopDisplayWidthHeader, "320")
		r.Header.Set(v1.DesktopDisplayHeightHeader, "200")
		r.Header.Set(v1.DesktopScaleFactorHeader, "1.5")
	}
	changed := frameStep(t, "t1", "o2")
	changed.modify = func(r *http.Response) {
		frame.modify(r)
		r.Header.Set(v1.DesktopObservationIDHeader, "o2")
		r.Header.Set(v1.DesktopScaleFactorHeader, "2")
	}
	key := v1.DesktopStrictAction{Kind: "key", Key: "enter", ExpectedEpoch: 1, ControlToken: "t1", ObservationID: "o1"}
	h, created := openScript(t, strictRequest("shared"), frame, desktopStep{route: strictAction, body: key, reply: strictReceipt("agent", 1)}, changed)
	if len(created.Displays) != 1 || created.Displays[0].X != -320 {
		t.Fatalf("lost discovered display %+v", created.Displays)
	}
	created.Displays[0].ScaleFactor = 2
	if got, err := h.Screenshot(ctx, "t1"); err != nil || got.ScaleFactor != 1.5 || got.DisplayHeight != 200 {
		t.Fatalf("unexpected frame scale %g, %v", got.ScaleFactor, err)
	}
	alias := key
	alias.Key = "return"
	if _, err := h.Action(ctx, alias); !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Fatalf("unrequested key alias accepted: %v", err)
	}
	if _, err := h.Action(ctx, key); err != nil {
		t.Fatal(err)
	}
	if shot, err := h.Screenshot(ctx, "t1"); err == nil || shot.PNG != nil {
		t.Fatal("accepted a changed display scale")
	}
}

const strictTree = strictSnapshot + "?includeTree=true&windowId=w%3A1%26x"

func windowSnapshot(id string, tree bool) v1.DesktopSnapshot {
	w := v1.DesktopWindow{ID: "w:1&x", Title: "Test", DisplayID: "d", PID: 123}
	s := v1.DesktopSnapshot{
		ObservationID: id, DisplayID: "d", Width: 320, Height: 200, Windows: []v1.DesktopWindow{w}, Displays: []v1.DesktopDisplay{},
	}
	if id != "" {
		s.ControlOwner, s.ControlEpoch = "agent", 1
	}
	if tree {
		s.ElementsWindowID = w.ID
		s.Elements = []v1.DesktopUIElement{{Ref: "e1", WindowID: w.ID, Enabled: true, Actions: []string{"set_value"}}}
	}
	return s
}

func TestStrictReadOnlyObservation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	list, tree := windowSnapshot("", false), windowSnapshot("", true)
	h, created := openScript(t, strictRequest("read_only"),
		desktopStep{route: strictSnapshot, reply: list}, desktopStep{route: strictTree, reply: tree},
		desktopStep{route: strictTree, status: 403, reply: v1.Error{Code: "denied", Message: "permission lost"}},
		desktopStep{route: strictClose, status: 204},
	)
	if created.Control.Mode != "read_only" || created.Control.Token != "" {
		t.Fatal("read-only lease issued")
	}
	if _, err := h.Screenshot(ctx, ""); !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Fatalf("unbound screenshot: %v", err)
	}
	if _, err := h.Snapshot(ctx, "t1", v1.DesktopElementQuery{}); err == nil {
		t.Fatal("read-only snapshot accepted a token")
	}
	listed, err := h.Snapshot(ctx, "", v1.DesktopElementQuery{})
	if err != nil || len(listed.Windows) != 1 {
		t.Fatalf("list %+v, %v", listed, err)
	}
	q := v1.DesktopElementQuery{IncludeTree: true, WindowID: listed.Windows[0].ID}
	if snap, err := h.Snapshot(ctx, "", q); err != nil || len(snap.Elements) != 1 {
		t.Fatalf("tree %+v, %v", snap, err)
	}
	var api *APIError
	if _, err := h.Snapshot(ctx, "", q); !errors.As(err, &api) || api.Status != 403 {
		t.Fatalf("failed tree: %v", err)
	}
	if _, err := h.Control(ctx, v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1}, "sig"); !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Fatalf("read-only takeover: %v", err)
	}
	if _, err := h.Action(ctx, strictClick()); !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Fatalf("read-only action: %v", err)
	}
	if err := h.Close(ctx); err != nil {
		t.Fatal(err)
	}
	req := strictRequest("read_only")
	req.Require.Observations = []string{"screenshot"}
	h, _ = openScript(t, req, frameStep(t, "", ""))
	if shot, err := h.Screenshot(ctx, ""); err != nil || shot.PNG == nil || shot.ObservationID != "" {
		t.Fatalf("read-only screenshot %v", err)
	}
}

func TestStrictTargetedUsesObservedElement(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := v1.DesktopElementQuery{WindowID: "w:1&x", IncludeTree: true, Name: "中文 & Test", MaxDepth: 2}
	action := v1.DesktopStrictAction{
		Kind: "set_value", Mode: "accessibility", Ref: "e1", WindowID: q.WindowID,
		Text: new("中文"), ControlToken: "t1", ExpectedEpoch: 1, ObservationID: "o2",
	}
	receipt := strictReceipt("agent", 1)
	receipt.Method, receipt.Delivery = "accessibility", "verified"
	h, _ := openScript(t, strictRequest("targeted"),
		desktopStep{route: strictSnapshot, token: "t1", reply: windowSnapshot("o1", false)},
		desktopStep{route: strictSnapshot + "?includeTree=true&maxDepth=2&name=%E4%B8%AD%E6%96%87+%26+Test&windowId=w%3A1%26x", token: "t1", reply: windowSnapshot("o2", true)},
		desktopStep{route: strictAction, body: action, reply: receipt},
	)
	if _, err := h.Snapshot(ctx, "t1", q); !errors.Is(err, v1.ErrElementStale) {
		t.Fatalf("tree before windows: %v", err)
	}
	if _, err := h.Snapshot(ctx, "t1", v1.DesktopElementQuery{}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []v1.DesktopElementQuery{{IncludeTree: true}, {IncludeTree: true, WindowID: "other"}, {WindowTitle: "Test"}} {
		if _, err := h.Snapshot(ctx, "t1", bad); err == nil {
			t.Fatal("implicit/unlisted target")
		}
	}
	got, err := h.Snapshot(ctx, "t1", q)
	if err != nil || got.ObservationID != "o2" {
		t.Fatalf("tree %+v, %v", got, err)
	}
	got.Elements[0].Actions[0] = "invoke"
	for _, mutate := range []func(*v1.DesktopStrictAction){
		func(a *v1.DesktopStrictAction) { a.WindowID = "other" },
		func(a *v1.DesktopStrictAction) { a.Ref = "other" },
		func(a *v1.DesktopStrictAction) { a.ObservationID = "o1" },
		func(a *v1.DesktopStrictAction) { a.Kind, a.Text = "invoke", nil },
		func(a *v1.DesktopStrictAction) { a.Mode = "auto" },
	} {
		bad := action
		mutate(&bad)
		if _, err := h.Action(ctx, bad); err == nil {
			t.Fatal("unobserved action")
		}
	}
	if result, err := h.Action(ctx, action); err != nil || result.Delivery != "verified" {
		t.Fatalf("target readback %+v, %v", result, err)
	}
}

func TestStrictTargetedRejectsInvalidSnapshot(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(*v1.DesktopSnapshot){
		"missing observation":  func(s *v1.DesktopSnapshot) { s.ObservationID = "" },
		"replayed observation": func(s *v1.DesktopSnapshot) { s.ObservationID = "o1" },
		"stale epoch":          func(s *v1.DesktopSnapshot) { s.ControlEpoch++ },
		"other display":        func(s *v1.DesktopSnapshot) { s.Windows[0].DisplayID = "other" },
		"replaced window":      func(s *v1.DesktopSnapshot) { s.Windows[0].PID++ },
		"missing window":       func(s *v1.DesktopSnapshot) { s.Windows = []v1.DesktopWindow{} },
		"duplicate window":     func(s *v1.DesktopSnapshot) { s.Windows = append(s.Windows, s.Windows[0]) },
		"other element":        func(s *v1.DesktopSnapshot) { s.Elements[0].WindowID = "other" },
		"locked":               func(s *v1.DesktopSnapshot) { s.DesktopLocked = true },
		"bad mapping":          func(s *v1.DesktopSnapshot) { s.Displays = []v1.DesktopDisplay{{ID: "d", Width: 320, Height: 200}} },
	} {
		t.Run(name, func(t *testing.T) {
			bad := windowSnapshot("o2", true)
			mutate(&bad)
			h, _ := openScript(t, strictRequest("targeted"),
				desktopStep{route: strictSnapshot, token: "t1", reply: windowSnapshot("o1", false)},
				desktopStep{route: strictTree, token: "t1", reply: bad},
			)
			if _, err := h.Snapshot(t.Context(), "t1", v1.DesktopElementQuery{}); err != nil {
				t.Fatal(err)
			}
			query := v1.DesktopElementQuery{WindowID: "w:1&x", IncludeTree: true}
			if got, err := h.Snapshot(t.Context(), "t1", query); err == nil || len(got.Elements) != 0 || got.ObservationID != "" {
				t.Fatalf("published invalid tree %+v, %v", got, err)
			}
		})
	}
}

func TestStrictSnapshotChecksOptionalFrameHeaders(t *testing.T) {
	t.Parallel()
	req := strictRequest("targeted")
	query := v1.DesktopElementQuery{WindowID: "w:1&x", IncludeTree: true}
	list, tree := windowSnapshot("o1", false), windowSnapshot("o2", true)
	tree.Displays = strictOffer(req).Displays
	for name, header := range map[string]http.Header{
		"width":             {v1.DesktopWidthHeader: {"319"}},
		"height":            {v1.DesktopHeightHeader: {"201"}},
		"display width":     {v1.DesktopDisplayWidthHeader: {"640"}},
		"display height":    {v1.DesktopDisplayHeightHeader: {"400"}},
		"duplicate width":   {v1.DesktopWidthHeader: {"320", "320"}},
		"duplicate scale":   {v1.DesktopScaleFactorHeader: {"1.5", "1.5"}},
		"invalid scale":     {v1.DesktopScaleFactorHeader: {"NaN"}},
		"infinite scale":    {v1.DesktopScaleFactorHeader: {"+Inf"}},
		"changed scale":     {v1.DesktopScaleFactorHeader: {"2"}},
		"cropped":           {v1.DesktopRegionHeader: {"1,1,100,100"}},
		"empty region":      {v1.DesktopRegionHeader: {""}},
		"wrong display":     {v1.DesktopDisplayIDHeader: {"other"}},
		"wrong observation": {v1.DesktopObservationIDHeader: {"o1"}},
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := openScript(t, req,
				desktopStep{route: strictSnapshot, token: "t1", reply: list, modify: func(r *http.Response) {
					r.Header.Set(v1.DesktopWidthHeader, "320")
					r.Header.Set(v1.DesktopHeightHeader, "200")
					r.Header.Set(v1.DesktopDisplayWidthHeader, "320")
					r.Header.Set(v1.DesktopDisplayHeightHeader, "200")
					r.Header.Set(v1.DesktopScaleFactorHeader, "1.5")
				}},
				desktopStep{route: strictTree, token: "t1", reply: tree, modify: func(r *http.Response) {
					for key, values := range header {
						r.Header[key] = values
					}
				}},
			)
			if _, err := h.Snapshot(t.Context(), "t1", v1.DesktopElementQuery{}); err != nil {
				t.Fatal(err)
			}
			if got, err := h.Snapshot(t.Context(), "t1", query); err == nil || got.ObservationID != "" || len(got.Elements) != 0 {
				t.Fatalf("returned invalid observation %q, %v", got.ObservationID, err)
			}
			if _, err := h.Snapshot(t.Context(), "t1", query); !errors.Is(err, v1.ErrElementStale) {
				t.Fatalf("previous window list survived failed observation: %v", err)
			}
		})
	}
}

func TestDesktopSnapshotsClearPasswordValues(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	query := v1.DesktopElementQuery{WindowID: "w:1&x", IncludeTree: true}
	tree := windowSnapshot("o2", true)
	tree.Elements[0].Password, tree.Elements[0].Value = true, "private"
	tree.Elements = append(tree.Elements, v1.DesktopUIElement{Ref: "e2", WindowID: query.WindowID, Value: "ordinary"})
	check := func(snapshot v1.DesktopSnapshot, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if len(snapshot.Elements) != 2 || !snapshot.Elements[0].Password || snapshot.Elements[0].Value != "" || snapshot.Elements[1].Value != "ordinary" {
			t.Fatal("expected only the password value to be cleared")
		}
	}
	h, _ := openScript(t, strictRequest("targeted"),
		desktopStep{route: strictSnapshot, token: "t1", reply: windowSnapshot("o1", false)},
		desktopStep{route: strictTree, token: "t1", reply: tree},
	)
	if _, err := h.Snapshot(ctx, "t1", v1.DesktopElementQuery{}); err != nil {
		t.Fatal(err)
	}
	check(h.Snapshot(ctx, "t1", query))
	c := desktopScript(t, desktopStep{route: strictTree, reply: tree}, desktopStep{route: strictSnapshot, reply: tree})
	check(c.DesktopSnapshotWithQuery(ctx, "m", "s", query))
	check(c.DesktopSnapshot(ctx, "m", "s"))
}

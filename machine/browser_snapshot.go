package machine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"

	"github.com/chromedp/chromedp"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

type browserElementRef struct {
	point         v1.BrowserPoint
	bbox          v1.BrowserRect
	name          string
	observationID string
}

func browserObservationID() string {
	var id [16]byte
	_, _ = rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

// Snapshot captures bounded, visible interactive elements. Refs refer to the
// exact observed DOM nodes (via a page-local Map), never a later nth-child match.
func (b *Browser) Snapshot(ctx context.Context) (v1.BrowserSnapshot, error) {
	var snapshot v1.BrowserSnapshot
	id := browserObservationID()
	var epoch, document uint64
	start := chromedp.ActionFunc(func(context.Context) error {
		b.ownerMu.Lock()
		epoch, document = b.epochLocked(), b.documentEpoch
		b.refs = nil
		b.ownerMu.Unlock()
		return nil
	})
	script := `(() => {
const nodes = new Map();
window.__gamSnapshot = {id: ` + browserJS(id) + `, nodes};
const elements = [];
const role = el => el.getAttribute('role') || ({a:'link',button:'button',textarea:'textbox',select:'combobox'}[el.localName]) || (el.localName === 'input' ? ({checkbox:'checkbox',radio:'radio',button:'button',submit:'button'}[el.type] || 'textbox') : 'button');
for (const el of document.querySelectorAll('a,button,input,textarea,select,[role="button"],[role="link"],[role="textbox"],[role="checkbox"],[role="radio"],[role="tab"],[role="menuitem"],[contenteditable="true"],[onclick]')) {
 if (elements.length >= 150) break;
 const r = el.getBoundingClientRect(), style = getComputedStyle(el);
 if (r.width <= 0 || r.height <= 0 || r.bottom <= 0 || r.right <= 0 || r.top >= innerHeight || r.left >= innerWidth || style.visibility === 'hidden' || style.display === 'none' || style.opacity === '0') continue;
 const ref = 'e' + (elements.length + 1);
 nodes.set(ref, el);
 const labelled = (el.getAttribute('aria-labelledby') || '').split(/\s+/).map(id => document.getElementById(id)?.textContent || '').join(' ').trim();
 const name = (el.getAttribute('aria-label') || labelled || Array.from(el.labels || []).map(l => l.textContent).join(' ') || el.innerText || el.getAttribute('title') || '').trim().slice(0,256);
 elements.push({ref, role:role(el), name, tag:el.localName, placeholder:(el.getAttribute('placeholder') || '').slice(0,256), value:el.type === 'password' ? '' : String(el.value || '').slice(0,2048), href:el.href || '', disabled:!!el.disabled || el.getAttribute('aria-disabled') === 'true', focused:document.activeElement === el, bbox:{x:r.x,y:r.y,width:r.width,height:r.height}});
}
return {url:location.href,title:document.title,viewport:{width:innerWidth,height:innerHeight},textPreview:(document.body?.innerText || '').slice(0,8000),elements};
})()`
	finish := chromedp.ActionFunc(func(context.Context) error {
		b.ownerMu.Lock()
		defer b.ownerMu.Unlock()
		if epoch != b.epochLocked() || document != b.documentEpoch {
			return errors.New("browser changed during snapshot; capture another observation")
		}
		b.cachedURL, b.cachedTitle = snapshot.URL, snapshot.Title
		if b.ownerLocked() == "agent" {
			b.observationNeeded = false
			b.refs = make(map[string]browserElementRef, len(snapshot.Elements))
			for _, el := range snapshot.Elements {
				b.refs[el.Ref] = browserElementRef{bbox: el.BBox, point: v1.BrowserPoint{X: el.BBox.X + el.BBox.Width/2, Y: el.BBox.Y + el.BBox.Height/2}, name: el.Name, observationID: id}
			}
		}
		snapshot.ObservationID = id
		snapshot.ControlOwner, snapshot.ControlEpoch, snapshot.ObservationNeeded = b.ownerLocked(), b.epochLocked(), b.observationNeeded
		if snapshot.Elements == nil {
			snapshot.Elements = []v1.BrowserSnapshotElement{}
		}
		return nil
	})
	err := b.run(ctx, start, chromedp.Evaluate(script, &snapshot), finish)
	if err == nil {
		b.notifyState()
	}
	return snapshot, err
}

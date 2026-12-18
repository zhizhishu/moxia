package staticsvg

import "testing"

func TestPassiveSVGSubset(t *testing.T) {
	for _, s := range []string{`<svg/>`, `<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1"><defs><linearGradient id="sh"><stop offset="1" stop-color="#abc"/></linearGradient></defs><circle r="1" fill="url(#sh)"/></svg>`} {
		if !Valid([]byte(s)) {
			t.Fatalf("rejected passive diagram")
		}
	}
	for _, s := range []string{`<svg/><svg/>`, `<svg><unknown/></svg>`, `<svg xmlns="urn:other"/>`, `<svg><style/></svg>`, `<svg><path fill="url(https://upstream.example/color)"/></svg>`, `<!DOCTYPE svg><svg/>`, `<svg onload=""/>`, `<svg><foreignObject/></svg>`} {
		if Valid([]byte(s)) {
			t.Fatal("unexpected SVG construct accepted")
		}
	}
}

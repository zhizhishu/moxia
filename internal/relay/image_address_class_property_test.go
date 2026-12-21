package relay

import (
	"math/rand"
	"net/netip"
	"testing"
)

// No URL, resolver, transport, or socket is used. Truth comes from the
// address class chosen before sampling, not from the production classifier.
func TestImageAddressClassProperty(t *testing.T) {
	const seed = 505041
	r := rand.New(rand.NewSource(seed))
	classes := []struct {
		name   string
		prefix [4]byte
		free   int
		public bool
	}{
		{"private", [4]byte{10}, 3, false},
		{"loopback", [4]byte{127}, 3, false},
		{"unspecified", [4]byte{}, 0, false},
		{"link-local", [4]byte{169, 254}, 2, false},
		{"multicast", [4]byte{239}, 3, false},
		{"documentation", [4]byte{192, 0, 2}, 1, false},
		{"public-unicast", [4]byte{8, 8}, 2, true},
	}
	seen := make([]int, len(classes))
	for i := 0; i < 1000; i++ {
		k := i % len(classes)
		c := classes[k]
		b := c.prefix
		for j := len(b) - c.free; j < len(b); j++ {
			b[j] = byte(r.Intn(256))
		}
		v4 := netip.AddrFrom4(b)
		mapped := netip.AddrFrom16(v4.As16())
		if !mapped.Is4In6() || mapped.Unmap() != v4 || isPublicImageAddr(v4) != c.public || isPublicImageAddr(mapped) != c.public {
			t.Fatalf("seed=%d sample=%d class=%s expected public=%t", seed, i, c.name, c.public)
		}
		seen[k]++
	}
	for k, n := range seen {
		if n == 0 {
			t.Fatalf("missing class %s", classes[k].name)
		}
	}
	for _, tc := range []struct {
		addr string
		want bool
	}{
		{"::", false}, {"::1", false}, {"fd00::1", false}, {"fe80::1", false},
		{"ff02::1", false}, {"2001:db8::1", false}, {"2606:4700::1", true},
	} {
		if isPublicImageAddr(netip.MustParseAddr(tc.addr)) != tc.want {
			t.Fatalf("IPv6 class mismatch for %s", tc.addr)
		}
	}
}

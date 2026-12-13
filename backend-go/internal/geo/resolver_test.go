package geo

import (
	"encoding/json"
	"io"
	"net/http"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func response(code int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func testResolver(env map[string]string, f transport) *Resolver {
	r := New(func(k string) string { return env[k] })
	if r != nil {
		r.client.Transport = f
	}
	return r
}

func TestNominatimSharingAndThrottle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var starts []time.Time
		r := testResolver(map[string]string{"GEOCODING_TIMEOUT_MS": "1500", "GEOCODING_USER_AGENT": "GeoTest", "GEOCODING_BASE_URL": "https://example.invalid/lookup"}, func(req *http.Request) (*http.Response, error) {
			starts = append(starts, time.Now())
			q := req.URL.Query()
			if req.URL.Path != "/lookup" || q.Get("format") != "jsonv2" || q.Get("layer") != "address" || q.Get("zoom") != "10" ||
				q.Get("accept-language") != "en" || q.Get("addressdetails") != "1" || q.Has("apiKey") || req.Header.Get("User-Agent") != "GeoTest" {
				t.Error("bad Nominatim request")
			}
			if len(starts) == 1 && (q.Get("lat") != "43.701" || q.Get("lon") != "-79.301") {
				t.Error("pin rounded before lookup")
			}
			time.Sleep(10 * time.Millisecond)
			return response(200, `{"address":{"town":"  North   York ","state":"Ontario","country":"Canada","country_code":"ca"}}`)
		})
		defer r.Close()
		pin := game.Pin{Lat: 43.701, Lng: -79.301}
		a := r.Start(pin)
		if status, _ := a.Result(); status != "pending" || r.Start(game.Pin{Lat: 43.702, Lng: -79.302}) != a {
			t.Fatal("no coalescing")
		}
		b := r.Start(game.Pin{Lat: 44})
		if b == nil || r.Start(game.Pin{Lat: 45}) != nil {
			t.Fatal("reservation outside timeout")
		}
		<-a.Done()
		if status, p := a.Result(); status != "resolved" || p.Label != "North York, Ontario, Canada" || p.CountryCode != "CA" || r.Start(pin) != a {
			t.Fatal(status, p)
		}
		<-b.Done()
		if len(starts) != 2 || starts[1].Sub(starts[0]) < time.Second {
			t.Fatal(starts)
		}
	})
}

func TestGeoapifyFailuresAndCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		r := testResolver(map[string]string{"GEOAPIFY_API_KEY": "fixture", "GEOCODING_CACHE_MAX_ENTRIES": "2",
			"GEOCODING_UNAVAILABLE_CACHE_TTL_MS": "1000", "GEOCODING_CACHE_TTL_MS": "5000"}, func(req *http.Request) (*http.Response, error) {
			q := req.URL.Query()
			if req.URL.Host != "api.geoapify.com" || q.Get("format") != "json" || q.Get("apiKey") != "fixture" || q.Has("zoom") {
				t.Error("bad Geoapify request")
			}
			calls++
			switch calls {
			case 1:
				return response(429, "busy")
			case 2:
				return response(200, "{")
			case 3:
				return response(200, `{"results":[]}`)
			default:
				return response(200, `{"results":[{"city":"Rome","country":"Italy"}]}`)
			}
		})
		defer r.Close()
		get := func(lat float64, want string) *Lookup {
			t.Helper()
			l := r.Start(game.Pin{Lat: lat})
			if l == nil {
				t.Fatal("unexpected rejection")
			}
			<-l.Done()
			if status, _ := l.Result(); status != want {
				t.Fatal(status, want)
			}
			return l
		}
		get(1, "unavailable")
		get(1, "unavailable")
		miss := get(1, "unavailable")
		if get(1, "unavailable") != miss || calls != 3 {
			t.Fatal("transient or empty response cached incorrectly")
		}
		time.Sleep(time.Second)
		hit := get(1, "resolved")
		other := get(2, "resolved")
		if get(1, "resolved") != hit {
			t.Fatal("missing cache hit")
		}
		get(3, "resolved")
		if get(2, "resolved") == other {
			t.Fatal("did not evict oldest")
		}
		latest := get(2, "resolved")
		time.Sleep(5 * time.Second)
		if get(2, "resolved") == latest {
			t.Fatal("stale response")
		}
	})
}

func TestDeadlineCapacityAndClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		if testResolver(map[string]string{"GEOCODING_ENABLED": "false"}, nil).Start(game.Pin{}) != nil {
			t.Fatal("disabled")
		}
		r := testResolver(map[string]string{"GEOAPIFY_API_KEY": "fixture"}, func(req *http.Request) (*http.Response, error) {
			<-req.Context().Done()
			return nil, req.Context().Err()
		})
		if r.Start(game.Pin{Lng: 181}) != nil {
			t.Fatal("invalid coordinate")
		}
		for i := range maxPending {
			if r.Start(game.Pin{Lat: float64(i)}) == nil {
				t.Fatal("early capacity limit")
			}
		}
		if r.Start(game.Pin{Lat: maxPending}) != nil {
			t.Fatal("capacity exceeded")
		}
		l := r.Start(game.Pin{})
		<-l.Done()
		if status, p := l.Result(); status != "unavailable" || p != nil {
			t.Fatal(status, p)
		}
		retry := r.Start(game.Pin{})
		if retry == nil || retry == l {
			t.Fatal("timeout cached")
		}
		r.Close()
		if status, _ := retry.Result(); status != "unavailable" || r.Start(game.Pin{}) != nil {
			t.Fatal("shutdown")
		}
	})
}

func TestPlaceParity(t *testing.T) {
	// Compare full label objects against the local Node parsers. No provider I/O.
	cases := []string{
		`{"address":{"municipality":"  Salut  ","region":"SALUT","country":"France","country_code":"fr"}}`,
		`{"type":"bay","address":{"country":"France"}}`,
		`{"type":"town","lat":"2","lon":"10","address":{"country":"France"}}`,
		`{"type":"administrative","lat":"2","lon":"10","boundingbox":["-10","10","175","-174"],"address":{"country":"Fiji"}}`,
		`{"type":"administrative","lat":"2","lon":"10","boundingbox":["-10","10","5","17"],"address":{"country":"France"}}`,
		`{"address":{"village":"No country"}}`,
		`{"results":[{"result_type":"city","country":"Fiji","lat":0,"lon":179,"country_code":"fJ"}]}`,
		`{"results":[{"result_type":"city","country":"France","lat":2,"lon":10}]}`,
		`{"results":[{"country":"France","rank":{"distance":100001}}]}`,
		`{"results":[{"country":"France","datasource":{"raw":{"natural":"open_water"}}}]}`,
		`{"results":[]}`,
	}
	var got []*Place
	for i, raw := range cases {
		var data fields
		if err := json.Unmarshal([]byte(raw), &data); err != nil {
			t.Fatal(err)
		}
		p, valid := parse(data, game.Pin{Lng: 179}, 100, data["results"] != nil)
		if !valid || (p != nil) != (i == 0 || i == 3 || i == 6) {
			t.Fatalf("case %d: %v", i, p)
		}
		got = append(got, p)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Log("Node unavailable, skipping cross-check")
		return
	}
	script := `const geo=require("../../../backend/geocoding")
 const records=JSON.parse(require("node:fs").readFileSync(0,"utf8"))
 console.log(JSON.stringify(records.map(r=>(r.results?geo.parseGeoapifyResponse:geo.parseNominatimResponse)(r,{lat:0,lng:179}))))`
	cmd := exec.CommandContext(t.Context(), node, "-e", script)
	cmd.Stdin = strings.NewReader("[" + strings.Join(cases, ",") + "]")
	b, err := cmd.CombinedOutput()
	var expected []*Place
	if err != nil || json.Unmarshal(b, &expected) != nil {
		t.Fatalf("%v %s", err, b)
	}
	if !reflect.DeepEqual(got, expected) {
		raw, _ := json.Marshal(got)
		t.Fatalf("Go %s vs Node %s", raw, b)
	}
}

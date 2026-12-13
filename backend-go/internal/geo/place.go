package geo

import (
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/jerryyou04/GeoTuring/backend-go/internal/game"
)

type fields = map[string]any

func object(v any) fields { f, _ := v.(fields); return f }

func text(v any, n int) string {
	s, _ := v.(string)
	s = strings.Join(strings.Fields(strings.ReplaceAll(s, "\x00", " ")), " ")
	for i, r := range s {
		n -= utf16.RuneLen(r)
		if n < 0 {
			return s[:i]
		}
	}
	return s
}

func first(data fields, keys ...string) string {
	for _, k := range keys {
		if s := text(data[k], 100); s != "" {
			return s
		}
	}
	return ""
}

var water = regexp.MustCompile(`(?i)(^|[^a-z])(bay|gulf|lake|ocean|reservoir|sea|strait|water)([^a-z]|$)`)

func parse(data fields, pin game.Pin, maxKM float64, geoapify bool) (*Place, bool) {
	rec := data
	addr := object(rec["address"])
	if geoapify {
		results, ok := data["results"].([]any)
		if !ok {
			return nil, false
		}
		if len(results) == 0 {
			return nil, true
		}
		rec = object(results[0])
		if rec == nil {
			return nil, false
		}
		addr = rec
	} else if addr == nil && rec["error"] == nil && rec["type"] == nil {
		return nil, false
	}
	raw := object(object(rec["datasource"])["raw"])
	for _, v := range []any{rec["category"], rec["type"], rec["addresstype"], rec["result_type"], raw["natural"], raw["place"], raw["water"], raw["waterway"]} {
		if water.MatchString(text(v, 100)) {
			return nil, true
		}
	}
	p := &Place{
		City:    first(addr, "city", "town", "village", "municipality", "hamlet", "locality", "suburb"),
		Region:  first(addr, "state", "region", "province", "state_district", "county"),
		Country: first(addr, "country"),
	}
	if p.Country == "" || distant(rec, pin, maxKM, geoapify) {
		return nil, true
	}
	code := strings.ToUpper(text(addr["country_code"], 3))
	if len(code) >= 2 && strings.Trim(code, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") == "" {
		p.CountryCode = code
	}
	var parts []string
	for _, part := range []string{p.City, p.Region, p.Country} {
		if part != "" && !slices.ContainsFunc(parts, func(v string) bool { return strings.EqualFold(v, part) }) {
			parts = append(parts, part)
		}
	}
	p.Label = strings.Join(parts, ", ")
	return p, true
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	default:
		return 0, false
	}
}

func distant(rec fields, pin game.Pin, maxKM float64, geoapify bool) bool {
	for _, v := range []any{rec["distance"], object(rec["rank"])["distance"]} {
		if meters, ok := number(v); ok && meters >= 0 {
			return meters > maxKM*1000
		}
	}
	if geoapify {
		switch strings.ToLower(first(rec, "result_type")) {
		case "amenity", "building", "city", "locality", "place", "street", "suburb":
		default:
			return false
		}
	} else if strings.EqualFold(first(rec, "type"), "administrative") {
		// A valid boundary may have a centroid far from the clicked point.
		if contains(rec["boundingbox"], pin) {
			return false
		}
	} else {
		switch strings.ToLower(first(rec, "addresstype", "type")) {
		case "amenity", "building", "city", "hamlet", "house", "locality", "place", "road", "shop", "suburb", "town", "village":
		default:
			return false
		}
	}
	lat, okLat := number(rec["lat"])
	lng, okLng := number(rec["lon"])
	if !okLng {
		lng, okLng = number(rec["lng"])
	}
	p := game.Pin{Lat: lat, Lng: lng}
	return okLat && okLng && p.Valid() && pin.DistanceKM(p) > maxKM
}

func contains(raw any, pin game.Pin) bool {
	b, ok := raw.([]any)
	if !ok || len(b) < 4 {
		return false
	}
	south, okS := number(b[0])
	north, okN := number(b[1])
	west, okW := number(b[2])
	east, okE := number(b[3])
	if !okS || !okN || !okW || !okE || pin.Lat < south || pin.Lat > north {
		return false
	}
	if west > east {
		return pin.Lng >= west || pin.Lng <= east
	}
	return pin.Lng >= west && pin.Lng <= east
}

package game

import "math"

type Pin struct {
	Lat, Lng float64
}

// Valid reports whether both coordinates are finite and in range.
func (p Pin) Valid() bool {
	return p.Lat >= -90 && p.Lat <= 90 && p.Lng >= -180 && p.Lng <= 180
}

type Location struct {
	Pin
	Region, Country string
}

// Rough returns a location safe to keep in the waiting queue and game.
// A player's guess retains full precision.
func (l Location) Rough() Location {
	l.Lat = roundJS(l.Lat*10) / 10
	l.Lng = roundJS(l.Lng*10) / 10
	l.Region = cleanText(l.Region, 80)
	l.Country = cleanText(l.Country, 80)
	if l.Country == "" {
		l.Country = "Unknown"
	}
	return l
}

// Math.round in JavaScript breaks exact ties toward positive infinity.
func roundJS(n float64) float64 {
	lo := math.Floor(n)
	if n-lo >= 0.5 {
		return lo + 1
	}
	return lo
}

// DistanceKM returns the same unrounded great-circle distance used in scoring.
func (p Pin) DistanceKM(other Pin) float64 { return distanceKM(p, other) }

func distanceKM(a, b Pin) float64 {
	const radius = 6371
	const rad = math.Pi / 180
	dLat := math.Sin((b.Lat - a.Lat) * rad / 2)
	dLng := math.Sin((b.Lng - a.Lng) * rad / 2)
	h := dLat*dLat + math.Cos(a.Lat*rad)*math.Cos(b.Lat*rad)*dLng*dLng
	// Rounding can otherwise put antipodal points just outside the domain.
	h = min(1, max(0, h))
	return 2 * radius * math.Atan2(math.Sqrt(h), math.Sqrt(1-h))
}

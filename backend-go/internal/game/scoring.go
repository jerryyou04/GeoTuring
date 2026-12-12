package game

// Guess deliberately has no client-supplied place label. A later geocoder can
// decorate the reveal without changing the score.
type Guess struct {
	Identity Identity
	Pin      *Pin
	Model    ModelFamily
}

func (guess Guess) normalized() Guess {
	if guess.Identity != Human && guess.Identity != AI {
		return Guess{}
	}
	if guess.Identity == Human && guess.Pin != nil && guess.Pin.Valid() {
		pin := *guess.Pin
		guess.Pin = &pin
	} else {
		guess.Pin = nil
	}
	if !guess.Model.valid() {
		guess.Model = ""
	}
	return guess
}

type RoundType string

const (
	LocationRound RoundType = "location"
	ModelRound    RoundType = "modelFamily"
)

// Read and Round are each worth one point. A nil distance distinguishes a
// missing comparison from a perfect pin.
type Score struct {
	Read       int
	Round      float64
	Type       RoundType
	DistanceKM *int
}

func score(guess Guess, actual Player) Score {
	s := Score{Type: LocationRound}
	if actual.Kind == AI {
		s.Type = ModelRound
	}
	if guess.Identity != actual.Kind {
		return s
	}
	s.Read = 1
	if actual.Kind == AI {
		if guess.Model == actual.Model {
			s.Round = 1
		}
	} else if guess.Pin != nil {
		d := distanceKM(*guess.Pin, actual.Location.Pin)
		s.Round = max(0, roundJS((1-d/10000)*10)/10)
		km := int(roundJS(d))
		s.DistanceKM = &km
	}
	return s
}

func (s Score) explanation(actual Player) string {
	if actual.Kind == AI {
		prefix := "The identity read was off."
		if s.Read == 1 {
			prefix = "You spotted the AI."
		}
		return prefix + " The AI round score is 1/1 only for the exact family: " + string(actual.Model) + "."
	}
	prefix := "The identity read was off."
	if s.Read == 1 {
		prefix = "You called the identity correctly."
	}
	if s.DistanceKM == nil {
		return prefix + " Your location score is 0/1 because no valid human-location comparison was available."
	}
	place := actual.Location.Country
	if actual.Location.Region != "" {
		place = actual.Location.Region + ", " + place
	}
	return prefix + " Your location score is out of 1, based on how close your pin was to " + place + "."
}

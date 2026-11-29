package openbesluitvorming

import (
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Jurisdiction kinds, as stored in jurisdictions.kind.
const (
	KindMunicipality = "municipality"
	KindProvince     = "province"
	KindWaterBoard   = "water_board"
)

// Jurisdiction is where a source's motions are filed.
type Jurisdiction struct {
	Key  string
	Kind string
	Name string
}

// displayNames fixes labels Open Besluitvorming spells loosely ("Fryslan",
// "Zuid Holland") or shortens ("Delfland").
var displayNames = map[string]string{
	"fryslan":                         "Fryslân",
	"noord-holland":                   "Noord-Holland",
	"zuid_holland":                    "Zuid-Holland",
	"wetterskip_fryslan":              "Wetterskip Fryslân",
	"aa-en-maas":                      "Waterschap Aa en Maas",
	"hunze-en-aa":                     "Waterschap Hunze en Aa's",
	"waterschap_amstel_gooi_en_vecht": "Waterschap Amstel, Gooi en Vecht",
	"hoogheemraadschap_van_delfland":  "Hoogheemraadschap van Delfland",
	"rijnland":                        "Hoogheemraadschap van Rijnland",
	"schieland_en_de_krimpenerwaard":  "Hoogheemraadschap van Schieland en de Krimpenerwaard",
	"stichtse_rijnlanden":             "Hoogheemraadschap De Stichtse Rijnlanden",
}

var waterBoardPrefix = regexp.MustCompile(`(?i)^(waterschap|hoogheemraadschap|wetterskip)\s+(van\s+)?`)

// JurisdictionFor maps a source to its jurisdiction. Gemeenten keep the
// source key as slug, as they always have; provincies and waterschappen get a
// slug from their name, since their source keys carry prefixes such as
// "provincie_" that read badly in a URL.
func JurisdictionFor(source Source) (Jurisdiction, bool) {
	switch source.OrganizationType {
	case "gemeente":
		return Jurisdiction{Key: "nl-gemeente-" + source.Key, Kind: KindMunicipality, Name: source.Label}, true
	case "provincie":
		name := displayName(source)
		return Jurisdiction{Key: "nl-provincie-" + slugify(name), Kind: KindProvince, Name: name}, true
	case "waterschap":
		name := displayName(source)
		if !waterBoardPrefix.MatchString(name) {
			name = "Waterschap " + name
		}
		return Jurisdiction{Key: "nl-waterschap-" + slugify(waterBoardPrefix.ReplaceAllString(name, "")), Kind: KindWaterBoard, Name: name}, true
	}
	return Jurisdiction{}, false
}

func displayName(source Source) string {
	if name, ok := displayNames[source.Key]; ok {
		return name
	}
	words := strings.Fields(source.Label)
	if len(words) > 1 && strings.EqualFold(words[0], "provincie") {
		words = words[1:]
	}
	for i, word := range words {
		switch lower := strings.ToLower(word); lower {
		case "en", "van", "de", "het":
			if i > 0 {
				words[i] = lower
			}
		}
	}
	return strings.Join(words, " ")
}

func slugify(name string) string {
	var builder strings.Builder
	dash := false
	for _, r := range norm.NFD.String(strings.ToLower(name)) {
		switch {
		case unicode.Is(unicode.Mn, r), r == '\'', r == '’':
			continue
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if dash && builder.Len() > 0 {
				builder.WriteByte('-')
			}
			builder.WriteRune(r)
			dash = false
		default:
			dash = true
		}
	}
	return builder.String()
}

// appointedSeatKeys are the geborgde zetels of a waterschap: seats appointed
// by farmers, nature managers and businesses, not elected. Keys as PartyKey
// returns them.
var appointedSeatKeys = []string{"ongebouwd", "agrarisch", "natuurterreinen", "bedrijven", "bedrijfsgebouwd", "geborgdezetels"}

// AppointedSeatKeys returns the party keys of geborgde zetels.
func AppointedSeatKeys() []string {
	return append([]string(nil), appointedSeatKeys...)
}

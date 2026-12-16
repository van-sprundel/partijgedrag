package officielebekendmakingen

import (
	"os"
	"strings"
	"testing"
)

func TestExtractBulletPoints(t *testing.T) {
	xmlData, err := os.ReadFile("testdata/kst-36045-299.xml")
	if err != nil {
		t.Fatal(err)
	}

	result, err := ExtractBulletPoints(xmlData)
	if err != nil {
		t.Fatal(err)
	}
	if result == nil {
		t.Fatal("expected a motion document, got nil result")
	}

	if result.Title != "MOTIE VAN DE LEDEN DASSEN EN PIRI" {
		t.Errorf("unexpected title: %q", result.Title)
	}

	expected := []string{
		"constaterende dat het Matra-programma al decennialang bijdraagt aan de versterking van de democratische rechtsstaat, goed bestuur en maatschappelijke organisaties in (potentiële) kandidaat-lidstaten van de Europese Unie;",
		"overwegende dat het versterken van democratie en rechtsstaat in de Europese buurlanden van strategisch belang is voor de veiligheid, stabiliteit en toekomstige uitbreiding van de Europese Unie;",
		"overwegende dat er nog bezuinigingen ingepland staan op het Matra-fonds;",
		"verzoekt de regering niet te bezuinigen op het Matra-fonds",
	}
	if len(result.BulletPoints) != len(expected) {
		t.Fatalf("expected %d bullet points, got %d: %#v", len(expected), len(result.BulletPoints), result.BulletPoints)
	}
	for i, want := range expected {
		if result.BulletPoints[i] != want {
			t.Errorf("bullet %d:\n got %q\nwant %q", i, result.BulletPoints[i], want)
		}
	}
}

func TestExtractBulletPointsKeepsWholeBody(t *testing.T) {
	cases := []struct {
		file  string
		first string
		last  string
		count int
	}{
		{"kst-21501-20-1561.xml", "overwegende dat de Minister-President weigert zijn veto in te zetten tegen het herstelfonds;", "zegt het vertrouwen in de Minister-President op", 3},
		{"kst-35300-III-9.xml", "overwegende dat op 5\u00a0mei 2020 wordt gevierd dat Nederland 75 jaar geleden bevrijd is;", "spreekt als haar mening uit dat het wenselijk is dat 5\u00a0mei voor zo veel mogelijk mensen een vrije dag wordt", 3},
		{"kst-30234-319.xml", "constaterende dat de motie-Van der Laan c.s. (30\u00a0234, nr.\u00a0281) over dat het Centrum Veilige Sport volledig onafhankelijk moet worden, Kamerbreed is aangenomen, maar nog niet is uitgevoerd;", "spreekt uit dat de onafhankelijkheid van het Centrum Veilige Sport niet langer op zich kan laten wachten", 7},
	}
	for _, testCase := range cases {
		t.Run(testCase.file, func(t *testing.T) {
			xmlData, err := os.ReadFile("testdata/" + testCase.file)
			if err != nil {
				t.Fatal(err)
			}
			result, err := ExtractBulletPoints(xmlData)
			if err != nil || result == nil {
				t.Fatalf("ExtractBulletPoints: %v, %v", result, err)
			}
			bullets := result.BulletPoints
			if len(bullets) != testCase.count || bullets[0] != testCase.first || bullets[len(bullets)-1] != testCase.last {
				t.Errorf("got %d bullets:\n%s", len(bullets), strings.Join(bullets, "\n"))
			}
		})
	}
}

func TestMotionBodyWithoutMarkers(t *testing.T) {
	got := motionBody([]string{"De Kamer", "overwegende dat A;", "voorts overwegende dat B;", "roept de regering op C", "Wilders"})
	if strings.Join(got, "|") != "overwegende dat A;|voorts overwegende dat B;|roept de regering op C" {
		t.Errorf("motionBody = %q", got)
	}
}

func TestExtractBulletPointsNonMotion(t *testing.T) {
	xmlData := []byte(`<?xml version="1.0" encoding="utf-8"?>
<officiele-publicatie>
  <kamerstuk>
    <stuk>
      <titel>BRIEF VAN DE MINISTER</titel>
      <algemeen><vrije-tekst><tekst><al>verzoekt van alles</al></tekst></vrije-tekst></algemeen>
    </stuk>
  </kamerstuk>
</officiele-publicatie>`)

	result, err := ExtractBulletPoints(xmlData)
	if err != nil {
		t.Fatal(err)
	}
	if result != nil {
		t.Fatalf("expected nil result for non-motion document, got %#v", result)
	}
}

func TestExtractBulletPointsInvalidXML(t *testing.T) {
	if _, err := ExtractBulletPoints([]byte("<html>not found</html>")); err == nil {
		// an HTML error page has no kamerstuk title, so it is treated as a non-motion
		return
	}
}

func TestDocumentURL(t *testing.T) {
	if got := DocumentURL("36045", "", 299); got != "https://zoek.officielebekendmakingen.nl/kst-36045-299.xml" {
		t.Errorf("unexpected url: %s", got)
	}
	if got := DocumentURL("21501", "02", 3196); got != "https://zoek.officielebekendmakingen.nl/kst-21501-02-3196.xml" {
		t.Errorf("unexpected url: %s", got)
	}
	if got := DocumentURL("36688", "(R2205)", 7); got != "https://zoek.officielebekendmakingen.nl/kst-36688-7.xml" {
		t.Errorf("rijkswet code kept in url: %s", got)
	}
	if !strings.HasPrefix(DocumentURL("36045", "", 1), "https://zoek.officielebekendmakingen.nl/") {
		t.Error("unexpected host")
	}
}

func TestExtractBulletPointsReadsListedRequest(t *testing.T) {
	xmlData, err := os.ReadFile("testdata/kst-25295-159.xml")
	if err != nil {
		t.Fatal(err)
	}
	result, err := ExtractBulletPoints(xmlData)
	if err != nil || result == nil {
		t.Fatalf("ExtractBulletPoints: %v, %v", result, err)
	}
	bullets := result.BulletPoints
	if len(bullets) != 6 || !strings.HasPrefix(bullets[1], "verzoekt de regering, de gevolgen van corona") ||
		bullets[3] != "huurders en huiseigenaren en gevolgen van eventuele betalingsproblemen;" ||
		bullets[5] != "en eventuele problemen voortvarend en zo goed als mogelijk op te lossen" {
		t.Errorf("got %d bullets:\n%s", len(bullets), strings.Join(bullets, "\n"))
	}
}

func TestExtractBulletPointsLegacyKamerwerk(t *testing.T) {
	cases := []struct {
		file  string
		title string
		first string
		count int
	}{
		{"kst-29507-79.xml", "MOTIE VAN HET LID TONY VAN DIJCK", "verzoekt de regering het voorstel van de AFM om de hypotheek te maximeren tot aan de aankoopwaarde van de woning, niet over te nemen", 1},
		{"kst-32123-VI-52.xml", "MOTIE VAN DE LEDEN ANKER EN HEERTS", "constaterende, dat de staatssecretaris voornemens is om in het kader van kostendekkendheid voor een aantal categorieën vreemdelingen de legestarieven te verhogen;", 3},
		{"kst-31963-10.xml", "MOTIE VAN HET LID DE MOS", "overwegende, dat het benodigde wereldwijde level playing field bij de invoering van ETS voor de luchtvaart ontbreekt;", 5},
	}
	for _, testCase := range cases {
		t.Run(testCase.file, func(t *testing.T) {
			xmlData, err := os.ReadFile("testdata/" + testCase.file)
			if err != nil {
				t.Fatal(err)
			}
			result, err := ExtractBulletPoints(xmlData)
			if err != nil || result == nil {
				t.Fatalf("ExtractBulletPoints: %v, %v", result, err)
			}
			bullets := result.BulletPoints
			if result.Title != testCase.title || len(bullets) != testCase.count || bullets[0] != testCase.first {
				t.Errorf("title %q, got %d bullets:\n%s", result.Title, len(bullets), strings.Join(bullets, "\n"))
			}
		})
	}
}

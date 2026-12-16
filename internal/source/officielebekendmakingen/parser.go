package officielebekendmakingen

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"regexp"
	"strings"

	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/transform"
)

var (
	motionTitleRegex = regexp.MustCompile(`\bmotie\b`)
	// The body of a motion sits between "gehoord de beraadslaging" and the
	// closing formula; the request is not always "verzoekt" ("spreekt uit",
	// "zegt het vertrouwen op", "roept op") and considerations can start
	// with "voorts" or "tevens".
	bodyStart  = regexp.MustCompile(`^gehoord de beraadslaging`)
	bodyEnd    = regexp.MustCompile(`^en gaa[tn] over tot de orde`)
	bodyPrefix = regexp.MustCompile(`^(?:(?:voorts|tevens|mede) )?(?:constaterende|overwegende|verzoekt|spreekt|roept|draagt|zegt|keurt|vraagt|nodigt)\b`)
	markup     = regexp.MustCompile(`<[^>]*>`)
	whitespace = regexp.MustCompile(`\s+`)
)

// al keeps its inner markup: references (<extref>) sit inside a sentence.
type al struct {
	Content string `xml:",innerxml"`
}

func (paragraph al) text() string {
	text := html.UnescapeString(markup.ReplaceAllString(paragraph.Content, ""))
	return strings.TrimSuffix(strings.TrimSpace(whitespace.ReplaceAllString(text, " ")), ",")
}

// tekst collects every <al> in document order, also those nested in an
// <al-groep> or a <lijst>: a request often lists its points
// ("verzoekt de regering: – …; – …").
type tekst struct {
	Titel string
	Al    []al
}

func (body *tekst) UnmarshalXML(decoder *xml.Decoder, start xml.StartElement) error {
	for {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		switch element := token.(type) {
		case xml.StartElement:
			switch element.Name.Local {
			case "al":
				var paragraph al
				if err := decoder.DecodeElement(&paragraph, &element); err != nil {
					return err
				}
				body.Al = append(body.Al, paragraph)
			case "titel":
				var title al
				if err := decoder.DecodeElement(&title, &element); err != nil {
					return err
				}
				if body.Titel == "" {
					body.Titel = title.text()
				}
			}
		case xml.EndElement:
			if element.Name == start.Name {
				return nil
			}
		}
	}
}

type vrijeTekst struct {
	Tekst tekst `xml:"tekst"`
}

type algemeen struct {
	VrijeTekst vrijeTekst `xml:"vrije-tekst"`
}

type stuk struct {
	Titel    string   `xml:"titel"`
	Algemeen algemeen `xml:"algemeen"`
}

type kamerstuk struct {
	Stuk stuk `xml:"stuk"`
}

type officielePublicatie struct {
	Kamerstuk kamerstuk `xml:"kamerstuk"`
	// kamerwrk, the pre-2010 format: <body><stuk> (or <wet>) holding <titel> and flat <al>s
	Legacy tekst `xml:"body"`
}

type DocumentResult struct {
	Title        string
	BulletPoints []string
}

// ExtractBulletPoints parses a kamerstuk XML publication and returns the
// motion's bullet points. It returns (nil, nil) when the document is not a motion.
func ExtractBulletPoints(xmlData []byte) (*DocumentResult, error) {
	var doc officielePublicatie

	decoder := xml.NewDecoder(bytes.NewReader(xmlData))
	decoder.CharsetReader = func(charset string, input io.Reader) (io.Reader, error) {
		switch strings.ToLower(charset) {
		case "us-ascii":
			return input, nil
		case "iso-8859-1", "latin1":
			return transform.NewReader(input, charmap.ISO8859_1.NewDecoder()), nil
		case "windows-1252":
			return transform.NewReader(input, charmap.Windows1252.NewDecoder()), nil
		default:
			return nil, fmt.Errorf("unsupported charset: %s", charset)
		}
	}

	if err := decoder.Decode(&doc); err != nil {
		return nil, fmt.Errorf("parsing XML: %w", err)
	}

	title := strings.TrimSpace(doc.Kamerstuk.Stuk.Titel)
	paragraphSource := doc.Kamerstuk.Stuk.Algemeen.VrijeTekst.Tekst.Al
	if title == "" {
		title, paragraphSource = doc.Legacy.Titel, doc.Legacy.Al
	}
	if title == "" || !motionTitleRegex.MatchString(strings.ToLower(title)) {
		return nil, nil
	}

	var paragraphs []string
	for _, paragraph := range paragraphSource {
		if text := paragraph.text(); text != "" {
			paragraphs = append(paragraphs, text)
		}
	}

	return &DocumentResult{
		Title:        title,
		BulletPoints: motionBody(paragraphs),
	}, nil
}

// motionBody keeps every paragraph between the preamble and the closing
// formula. Without both markers it falls back to the paragraphs that start
// like a consideration or a request, so signatures never slip in.
func motionBody(paragraphs []string) []string {
	start, end := -1, -1
	for index, paragraph := range paragraphs {
		lower := strings.ToLower(paragraph)
		if start < 0 && bodyStart.MatchString(lower) {
			start = index + 1
		}
		if start >= 0 && bodyEnd.MatchString(lower) {
			end = index
			break
		}
	}
	if start >= 0 && end >= start {
		return paragraphs[start:end]
	}

	var body []string
	for _, paragraph := range paragraphs {
		if bodyPrefix.MatchString(strings.ToLower(paragraph)) {
			body = append(body, paragraph)
		}
	}
	return body
}

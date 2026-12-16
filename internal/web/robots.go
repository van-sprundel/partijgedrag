package web

import "net/http"

const robotsTxt = `User-agent: *
Disallow: /api/
Disallow: /datakwaliteit
Disallow: /stemwijzer/resultaat/
Disallow: /coalitie/moties
Disallow: /partijgelijkenis/vergelijk?*category=
Disallow: /partijgelijkenis/vergelijk?*relation=
Disallow: /partijgelijkenis/vergelijk?*offset=
Disallow: /*limit=
Disallow: /*minCommon=
`

func serveRobots(response http.ResponseWriter, _ *http.Request) {
	response.Header().Set("Content-Type", "text/plain; charset=utf-8")
	response.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = response.Write([]byte(robotsTxt))
}

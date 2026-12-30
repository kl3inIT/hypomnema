package serviceproxy

import "net/http"

// TregID is the Integration identifier for treg.to (issue #2392).
const TregID = "treg"

// tregCatalog describes treg.to's read-only catalog/balance routes and `/call/*`, free or paid.
func tregCatalog() Catalog {
	return Catalog{
		Integration: TregID,
		Actions: []Action{
			{
				ID:      "treg.catalog",
				Service: "treg",
				Name:    "Browse treg catalog and balance",
				Text:    "Search endpoints, inspect pricing/reliability, or read prepaid balance (free, read-only)",
				Kind:    Reads,
				Routes: routes("", []string{http.MethodGet}, "/catalog/{path...}", "/orgs",
					"/orgs/{org_id}/balance"),
			},
			{
				ID:      "treg.call",
				Service: "treg",
				Name:    "Call a treg endpoint",
				Text:    "Invoke a treg endpoint: free with `<id>:free`, else paid per call under the cost ceiling",
				Kind:    Changes,
				Routes:  routes("", []string{http.MethodGet, http.MethodPost}, "/call/{path...}"),
			},
		},
	}
}

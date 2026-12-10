package serviceproxy

import "net/http"

// TregID is the Integration identifier for treg.to (issue #2392).
const TregID = "treg"

// tregCatalog describes treg.to's read-only catalog/balance routes and paid `/call/*` routes.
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
				Routes:  routes("", []string{http.MethodGet}, "/catalog/{path...}", "/balance"),
			},
			{
				ID:      "treg.call",
				Service: "treg",
				Name:    "Call a treg endpoint",
				Text:    "Invoke a pay-per-call treg endpoint under the configured per-call cost ceiling",
				Kind:    Changes,
				Routes:  routes("", []string{http.MethodGet, http.MethodPost}, "/call/{path...}"),
			},
		},
	}
}

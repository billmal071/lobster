package provider

import "testing"

func TestProvidersThatSearchTMDBDeclareTMDBShapedIDs(t *testing.T) {
	for name, p := range map[string]Provider{
		"Soap2Day":   NewSoap2Day(),
		"TBCPLEmbed": NewTBCPLEmbed(nil),
		"VaPlayer":   NewVaPlayer(),
		"VidNest":    NewVidNest(),
		"Vidrock":    NewVidrock(),
	} {
		if !MintsTMDBShapedIDs(p) {
			t.Errorf("%s does not declare TMDB-shaped IDs", name)
		}
	}
}

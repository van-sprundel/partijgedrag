package openbesluitvorming

import (
	"slices"
	"testing"
)

func TestJurisdictionFor(t *testing.T) {
	cases := []struct {
		source Source
		want   Jurisdiction
	}{
		{Source{Key: "utrecht", Label: "Utrecht", OrganizationType: "gemeente"},
			Jurisdiction{"nl-gemeente-utrecht", KindMunicipality, "Utrecht"}},
		{Source{Key: "provincie_limburg", Label: "Limburg", OrganizationType: "provincie"},
			Jurisdiction{"nl-provincie-limburg", KindProvince, "Limburg"}},
		{Source{Key: "provincie-utrecht", Label: "Provincie Utrecht", OrganizationType: "provincie"},
			Jurisdiction{"nl-provincie-utrecht", KindProvince, "Utrecht"}},
		{Source{Key: "fryslan", Label: "Fryslan", OrganizationType: "provincie"},
			Jurisdiction{"nl-provincie-fryslan", KindProvince, "Fryslân"}},
		{Source{Key: "zuid_holland", Label: "Zuid Holland", OrganizationType: "provincie"},
			Jurisdiction{"nl-provincie-zuid-holland", KindProvince, "Zuid-Holland"}},
		{Source{Key: "waterschap_limburg", Label: "Limburg", OrganizationType: "waterschap"},
			Jurisdiction{"nl-waterschap-limburg", KindWaterBoard, "Waterschap Limburg"}},
		{Source{Key: "hollandse_delta", Label: "Hollandse Delta", OrganizationType: "waterschap"},
			Jurisdiction{"nl-waterschap-hollandse-delta", KindWaterBoard, "Waterschap Hollandse Delta"}},
		{Source{Key: "de-dommel", Label: "De Dommel", OrganizationType: "waterschap"},
			Jurisdiction{"nl-waterschap-de-dommel", KindWaterBoard, "Waterschap De Dommel"}},
		{Source{Key: "hoogheemraadschap_van_delfland", Label: "Hoogheemraadschap Van Delfland", OrganizationType: "waterschap"},
			Jurisdiction{"nl-waterschap-delfland", KindWaterBoard, "Hoogheemraadschap van Delfland"}},
		{Source{Key: "hoogheemraadschap_hollands_noorderkwartier", Label: "Hoogheemraadschap Hollands Noorderkwartier", OrganizationType: "waterschap"},
			Jurisdiction{"nl-waterschap-hollands-noorderkwartier", KindWaterBoard, "Hoogheemraadschap Hollands Noorderkwartier"}},
		{Source{Key: "wetterskip_fryslan", Label: "Wetterskip Fryslan", OrganizationType: "waterschap"},
			Jurisdiction{"nl-waterschap-fryslan", KindWaterBoard, "Wetterskip Fryslân"}},
		{Source{Key: "hunze-en-aa", Label: "Hunze En Aa", OrganizationType: "waterschap"},
			Jurisdiction{"nl-waterschap-hunze-en-aas", KindWaterBoard, "Waterschap Hunze en Aa's"}},
		{Source{Key: "brabantse_delta", Label: "Brabantse Delta", OrganizationType: "waterschap"},
			Jurisdiction{"nl-waterschap-brabantse-delta", KindWaterBoard, "Waterschap Brabantse Delta"}},
	}
	for _, c := range cases {
		got, ok := JurisdictionFor(c.source)
		if !ok || got != c.want {
			t.Errorf("JurisdictionFor(%s) = %+v, %v; want %+v", c.source.Key, got, ok, c.want)
		}
	}
	if _, ok := JurisdictionFor(Source{Key: "all_ibabs", OrganizationType: "verzameling"}); ok {
		t.Error("JurisdictionFor accepted an aggregate")
	}
}

func TestPartyKeyStaten(t *testing.T) {
	for _, pair := range [][2]string{
		{"CDA (Statenleden)", "CDA"},
		{"Forum voor Democratie (Statenleden)", "Forum voor Democratie"},
		{"50PLUS (Statenlid)", "50PLUS"},
		{"Fractie Ongebouwd", "Ongebouwd"},
	} {
		if PartyKey(pair[0], "Limburg") != PartyKey(pair[1], "Limburg") {
			t.Errorf("%q and %q got different keys", pair[0], pair[1])
		}
	}
	if !slices.Contains(AppointedSeatKeys(), PartyKey("Fractie Natuurterreinen", "Delfland")) {
		t.Error("Natuurterreinen is not a geborgde zetel")
	}
}

package handlers

import (
	"encoding/json"
	"testing"

	"github.com/jonas/go_api/internal/control"
	"github.com/jonas/go_api/internal/store"
)

func TestValidLightSettings(t *testing.T) {
	b0, b40, k1000, k2700 := 0, 40, 1000, 2700
	col, bad := "#F80", "red"
	ok := []control.LightSettings{{Brightness: &b40}, {Kelvin: &k2700}, {Color: &col}}
	for _, s := range ok {
		if err := validLightSettings(&s); err != nil {
			t.Errorf("%+v: %v", s, err)
		}
	}
	s := control.LightSettings{Color: &col}
	_ = validLightSettings(&s)
	if *s.Color != "#ff8800" {
		t.Errorf("colour not normalised: %s", *s.Color)
	}
	for _, s := range []control.LightSettings{{Brightness: &b0}, {Kelvin: &k1000}, {Color: &bad},
		{Color: &col, Kelvin: &k2700}} {
		if err := validLightSettings(&s); err == nil {
			t.Errorf("%+v should fail", s)
		}
	}
}

func TestParseGroupLight(t *testing.T) {
	all := []store.Light{{ID: 1, Name: "TV Backlight"}, {ID: 2, Name: "Golvlampa"}}
	parse := func(s string) (store.GroupLight, error) {
		var v any
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			t.Fatal(err)
		}
		return parseGroupLight(v, all)
	}
	if m, err := parse(`2`); err != nil || m.ID != 2 || m.Brightness != nil {
		t.Errorf("2 = %+v, %v", m, err)
	}
	if m, err := parse(`"TV Backlight"`); err != nil || m.ID != 1 {
		t.Errorf("name = %+v, %v", m, err)
	}
	m, err := parse(`{"id":"TV Backlight","brightness":30,"color":"#00f"}`)
	if err != nil || m.ID != 1 || *m.Brightness != 30 || *m.Color != "#0000ff" || m.Kelvin != nil {
		t.Errorf("object = %+v, %v", m, err)
	}
	for _, s := range []string{`3`, `"Okänd"`, `{"id":1,"brightness":"hög"}`, `{"id":1,"brightness":101}`,
		`{"id":1,"color":"#00f","kelvin":3000}`, `{"brightness":30}`, `true`} {
		if _, err := parse(s); err == nil {
			t.Errorf("%s should fail", s)
		}
	}
}

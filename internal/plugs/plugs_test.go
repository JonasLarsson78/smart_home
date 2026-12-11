package plugs

import "testing"

func TestSetSkipsPlugsWithoutIPQuietly(t *testing.T) {
	var r Registry
	errs := r.Set([]Config{
		{ID: 1, Name: "Kontor", DeviceID: "dev1", Key: "0123456789abcdef", IP: "10.0.0.80", Version: "3.3"}, // gitleaks:allow (dummy test key)
		{ID: 2, Name: "Ny från appen", DeviceID: "dev2", Key: "0123456789abcdef", IP: "", Version: "3.3"},   // gitleaks:allow (dummy test key)
		{ID: 3, Name: "Trasig", DeviceID: "dev3", Key: "0123456789abcdef", IP: "10.0.0.81", Version: "9.9"}, // gitleaks:allow (dummy test key)
	})
	if len(r.List()) != 1 || r.List()[0].Name != "Kontor" {
		t.Fatalf("list = %+v", r.List())
	}
	if len(errs) != 1 { // only the bad version is an error; the missing IP is not
		t.Errorf("errs = %v", errs)
	}
}

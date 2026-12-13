package proxyspec

import "testing"

// Without the registered public-certificate check (the slim agent has none) every name is
// refused: a missing check never lets a name through.
func TestValidNameFailsClosedWithoutTheCheck(t *testing.T) {
	old := publicCert
	defer func() { publicCert = old }()
	publicCert = nil
	if err := ValidName("app.example.com"); err == nil {
		t.Fatal("a name passed with no public-certificate check")
	}
	SetPublicCertCheck(func(s string) bool { return s == "app.example.com" })
	if err := ValidName("app.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := ValidName("other.example.com"); err == nil {
		t.Fatal("the check was not used")
	}
	if err := ValidName("a{b}.example.com"); err == nil {
		t.Fatal("a brace passed")
	}
}

package validators

import "testing"

func TestIsValidStellarAddress(t *testing.T) {
	valid := "GCNIPSNVY5VAEAP3YNQWF7ZARHP5FZRE33XJO5CV7RET7XCZX3JGVUPE"
	if !IsValidStellarAddress(valid) {
		t.Fatalf("expected %s to be valid", valid)
	}
	invalid := []string{
		"",
		"not-an-address",
		// Same address with a corrupted final character (bad checksum).
		"GCNIPSNVY5VAEAP3YNQWF7ZARHP5FZRE33XJO5CV7RET7XCZX3JGVUPA",
		// Secret-key shaped / wrong version byte and length.
		"SCNIPSNVY5VAEAP3YNQWF7ZARHP5FZRE33XJO5CV7RET7XCZX3JGVUPE",
		valid + "A",
	}
	for _, addr := range invalid {
		if IsValidStellarAddress(addr) {
			t.Fatalf("expected %q to be invalid", addr)
		}
	}
}

func TestIsValidAssetCode(t *testing.T) {
	for _, code := range []string{"XLM", "USDC", "A", "ABC123456789"} {
		if !IsValidAssetCode(code) {
			t.Fatalf("expected %q to be a valid asset code", code)
		}
	}
	for _, code := range []string{"", "ABCDEFGHIJKLM", "USD-C", "USD C", "USDC!"} {
		if IsValidAssetCode(code) {
			t.Fatalf("expected %q to be an invalid asset code", code)
		}
	}
}

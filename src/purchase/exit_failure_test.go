package purchase

import "testing"

func TestGenericFailureDoesNotProveUnspent(t *testing.T) {
	if got := Interpret(1, nil); got.Kind != KindAmbiguous {
		t.Fatalf("generic failure classified as %q", got.Kind)
	}
}

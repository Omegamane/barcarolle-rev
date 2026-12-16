package app

import (
	"slices"
	"testing"
)

func TestNestedBundles(t *testing.T) {
	got := NestedBundles([]string{
		"battle/screen_effect/burst_cutin.assetbundle",
		"battle/screen_effect/burst_cutin/1.assetbundle",
		"battle/screen_effect/hit.assetbundle",
		"ui/common.assetbundle",
		"ui/common/x.assetbundle", // under ui/common.assetbundle's folder
		"ui/shop/top.assetbundle", // ui/shop is no bundle
		"a.assetbundle",
		"a/b/c.assetbundle", // two levels under a.assetbundle's folder
	})
	want := []string{"a/b/c.assetbundle", "battle/screen_effect/burst_cutin/1.assetbundle", "ui/common/x.assetbundle"}
	if !slices.Equal(got, want) {
		t.Fatalf("NestedBundles = %v, want %v", got, want)
	}
}

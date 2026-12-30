package server

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestNativeManagedProfileStepUpAndReadOnlyEngineChoice(t *testing.T) {
	old := JobOptions{M365NativeProfile: "old-profile"}
	if commandsChanged(old, old) {
		t.Fatal("unchanged profile requires a new confirmation")
	}
	if !commandsChanged(JobOptions{}, old) {
		t.Fatal("enabling certificate authority skips step-up")
	}
	next := old
	next.M365NativeProfile = "rotated"
	if !commandsChanged(old, next) {
		t.Fatal("changing profile skips step-up")
	}
	form := url.Values{"m365_form": []string{"1"}, "m365_native_profile": []string{"attacker-profile"}}
	r := httptest.NewRequest("POST", "/jobs", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.ParseForm()
	if o := optionsFromForm(r, old, false); o.M365NativeProfile != old.M365NativeProfile {
		t.Fatal("non-command role can change agent certificate profile")
	}
	a := nativePointID(strings.Repeat("a", 64), strings.Repeat("b", 64))
	b := nativePointID(strings.Repeat("b", 64), strings.Repeat("a", 64))
	if a == b || !fullNativeID(a) {
		t.Fatal("point identity is ambiguous")
	}
	if nativeM365RepoDir("TENANT", 42) == m365RepoDir("TENANT") {
		t.Fatal("native and legacy storage namespaces overlap")
	}
}

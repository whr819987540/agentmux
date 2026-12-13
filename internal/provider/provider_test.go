package provider

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type stubProvider struct {
	agentType string
	profiles  []Profile
}

func (s *stubProvider) Type() string { return s.agentType }

func (s *stubProvider) MatchCommand(paneCmd string, _ int) bool {
	return paneCmd == s.agentType
}

func (s *stubProvider) InspectPane(_ string, _ int, _ string) (*DetectedSession, error) {
	if len(s.profiles) == 0 {
		return &DetectedSession{AgentType: s.agentType}, nil
	}
	prof := s.profiles[0]
	return &DetectedSession{
		AgentType: s.agentType,
		Profile:   &prof,
	}, nil
}

func (s *stubProvider) Profiles() []Profile {
	return append([]Profile(nil), s.profiles...)
}

func (s *stubProvider) BuildLaunchPlan(_ LaunchRequest) (LaunchPlan, error) {
	return LaunchPlan{}, nil
}

func (s *stubProvider) ParseHook(_ []byte) (*HookSignal, error) {
	return nil, nil
}

func TestProviderProfilesPopulateAgentType(t *testing.T) {
	tmp := t.TempDir()
	mainDir := filepath.Join(tmp, "main")
	profilesDir := filepath.Join(tmp, "profiles")
	binDir := filepath.Join(tmp, "bin")

	for _, d := range []string{
		mainDir,
		filepath.Join(profilesDir, "acc2"),
		filepath.Join(profilesDir, "acc3"),
		binDir,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, bin := range []string{"agy", "agy2", "agy3"} {
		if err := os.WriteFile(filepath.Join(binDir, bin), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	agy := NewAGYProvider(AGYOptions{
		MainDir:     mainDir,
		ProfilesDir: profilesDir,
		BinDir:      binDir,
		ProcRoot:    filepath.Join(tmp, "proc"),
	})
	agyProfiles := agy.Profiles()
	if len(agyProfiles) != 3 {
		t.Fatalf("len(AGYProvider.Profiles()) = %d, want 3: %+v", len(agyProfiles), agyProfiles)
	}
	for _, prof := range agyProfiles {
		if prof.AgentType != "agy" {
			t.Errorf("AGY profile %q AgentType = %q, want %q", prof.ID, prof.AgentType, "agy")
		}
	}

	// Dynamic profile fallback for an undiscovered accN directory also gets AgentType="agy".
	dynProf := agy.profileForAccNumber(5, filepath.Join(profilesDir, "acc5"))
	if dynProf == nil || dynProf.ID != "agy5" || dynProf.AgentType != "agy" {
		t.Fatalf("profileForAccNumber(5) = %+v, want ID=agy5 AgentType=agy", dynProf)
	}

	claude := NewClaudeProvider(filepath.Join(tmp, "proc"))
	claudeProfiles := claude.Profiles()
	if len(claudeProfiles) != 1 {
		t.Fatalf("len(ClaudeProvider.Profiles()) = %d, want 1: %+v", len(claudeProfiles), claudeProfiles)
	}
	if claudeProfiles[0].ID != "claude" || claudeProfiles[0].AgentType != "claude" {
		t.Fatalf("Claude profile = %+v, want ID=claude AgentType=claude", claudeProfiles[0])
	}

	detClaude, err := claude.InspectPane("claude", 0, "")
	if err != nil {
		t.Fatalf("ClaudeProvider.InspectPane error = %v", err)
	}
	if detClaude.Profile == nil || detClaude.Profile.AgentType != "claude" {
		t.Fatalf("Claude InspectPane profile = %+v, want AgentType=claude", detClaude.Profile)
	}
}

func TestRegistryAllProfilesAndFindProfileAgentType(t *testing.T) {
	tmp := t.TempDir()
	mainDir := filepath.Join(tmp, "main")
	profilesDir := filepath.Join(tmp, "profiles")
	binDir := filepath.Join(tmp, "bin")

	for _, d := range []string{mainDir, filepath.Join(profilesDir, "acc2"), binDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, bin := range []string{"agy", "agy2"} {
		if err := os.WriteFile(filepath.Join(binDir, bin), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	agy := NewAGYProvider(AGYOptions{
		MainDir:     mainDir,
		ProfilesDir: profilesDir,
		BinDir:      binDir,
		ProcRoot:    filepath.Join(tmp, "proc"),
	})
	claude := NewClaudeProvider(filepath.Join(tmp, "proc"))
	customBlank := &stubProvider{
		agentType: "codex",
		profiles: []Profile{
			{ID: "codex-default", Label: "codex", Color: "#10B981"},
			{ID: "codex-explicit", Label: "codex-pro", AgentType: "codex-custom", Color: "#059669"},
		},
	}

	reg := NewRegistry(agy, claude, customBlank)

	all := reg.AllProfiles()
	wantTypes := map[string]string{
		"agy":            "agy",
		"agy2":           "agy",
		"claude":         "claude",
		"codex-default":  "codex",
		"codex-explicit": "codex-custom",
	}
	if len(all) != len(wantTypes) {
		t.Fatalf("len(AllProfiles()) = %d, want %d: %+v", len(all), len(wantTypes), all)
	}

	rawJSON, err := json.Marshal(all)
	if err != nil {
		t.Fatalf("json.Marshal(AllProfiles()) error = %v", err)
	}
	var decoded []map[string]any
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		t.Fatalf("json.Unmarshal error = %v", err)
	}
	for _, item := range decoded {
		id, _ := item["id"].(string)
		wantType, ok := wantTypes[id]
		if !ok {
			t.Fatalf("unexpected profile id in AllProfiles JSON: %q", id)
		}
		if gotType, _ := item["agent_type"].(string); gotType != wantType {
			t.Errorf("JSON profile %q agent_type = %q, want %q", id, gotType, wantType)
		}
	}

	for id, wantType := range wantTypes {
		prof, ok := reg.FindProfile(id)
		if !ok || prof == nil {
			t.Fatalf("FindProfile(%q) not found", id)
		}
		if prof.AgentType != wantType {
			t.Errorf("FindProfile(%q).AgentType = %q, want %q", id, prof.AgentType, wantType)
		}
	}

	if prof, ok := reg.FindProfile(""); ok || prof != nil {
		t.Errorf("FindProfile(\"\") = (%+v, %v), want (nil, false)", prof, ok)
	}
	if prof, ok := reg.FindProfile("nonexistent"); ok || prof != nil {
		t.Errorf("FindProfile(\"nonexistent\") = (%+v, %v), want (nil, false)", prof, ok)
	}

	// Registry.InspectPane also fills blank Profile.AgentType from provider.Type().
	det, err := reg.InspectPane("codex", 0, "")
	if err != nil {
		t.Fatalf("Registry.InspectPane(codex) error = %v", err)
	}
	if det == nil || det.Profile == nil || det.Profile.AgentType != "codex" {
		t.Fatalf("Registry.InspectPane(codex) = %+v, want Profile.AgentType=codex", det)
	}
}

func TestProfileJSONBackwardsCompatibility(t *testing.T) {
	// Marshaling with AgentType includes "agent_type" and omits internal fields.
	withType := Profile{
		ID:        "agy2",
		Label:     "agy2",
		AgentType: "agy",
		Color:     "#E65100",
		DataDir:   "/secret/data",
		Binary:    "/usr/local/bin/agy2",
	}
	data, err := json.Marshal(withType)
	if err != nil {
		t.Fatalf("json.Marshal(withType) error = %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("json.Unmarshal error = %v", err)
	}
	if m["id"] != "agy2" || m["label"] != "agy2" || m["agent_type"] != "agy" || m["color"] != "#E65100" {
		t.Fatalf("unexpected marshaled Profile map: %+v", m)
	}
	if _, hasDataDir := m["DataDir"]; hasDataDir {
		t.Errorf("DataDir should not be marshaled: %+v", m)
	}
	if _, hasBinary := m["Binary"]; hasBinary {
		t.Errorf("Binary should not be marshaled: %+v", m)
	}

	// Marshaling without AgentType omits "agent_type" (omitempty).
	withoutType := Profile{ID: "legacy", Label: "legacy", Color: "#000000"}
	dataNoType, err := json.Marshal(withoutType)
	if err != nil {
		t.Fatalf("json.Marshal(withoutType) error = %v", err)
	}
	var mNoType map[string]any
	if err := json.Unmarshal(dataNoType, &mNoType); err != nil {
		t.Fatalf("json.Unmarshal error = %v", err)
	}
	if _, exists := mNoType["agent_type"]; exists {
		t.Errorf("expected agent_type to be omitted when empty, got %+v", mNoType)
	}

	// Unmarshaling older JSON payload without "agent_type" succeeds cleanly.
	legacyJSON := `{"id":"agy","label":"agy","color":"#1565C0"}`
	var parsed Profile
	if err := json.Unmarshal([]byte(legacyJSON), &parsed); err != nil {
		t.Fatalf("json.Unmarshal(legacyJSON) error = %v", err)
	}
	if parsed.ID != "agy" || parsed.Label != "agy" || parsed.Color != "#1565C0" || parsed.AgentType != "" {
		t.Fatalf("unexpected legacy parsed Profile: %+v", parsed)
	}
}

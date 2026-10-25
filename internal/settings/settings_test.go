package settings

import (
	"strings"
	"testing"
)

const sample = "; This configuration file is a sample\r\n[/Script/Pal.PalGameWorldSettings]\r\n" +
	`OptionSettings=(Difficulty=None,DayTimeSpeedRate=1.000000,ServerName="PalBeans",ServerPassword="a,b(c)",bIsPvP=False,CrossplayPlatforms=(Steam,Xbox,PS5),PublicPort=8211,bShowPlayerList=True)` + "\r\n"

func TestParse(t *testing.T) {
	opts, err := Parse(sample)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Option{
		"Difficulty":         {Key: "Difficulty", Type: "raw", Value: "None"},
		"DayTimeSpeedRate":   {Key: "DayTimeSpeedRate", Type: "number", Value: "1.000000"},
		"ServerName":         {Key: "ServerName", Type: "string", Value: "PalBeans"},
		"ServerPassword":     {Key: "ServerPassword", Type: "string", Value: "a,b(c)"},
		"bIsPvP":             {Key: "bIsPvP", Type: "bool", Value: false},
		"CrossplayPlatforms": {Key: "CrossplayPlatforms", Type: "raw", Value: "(Steam,Xbox,PS5)"},
		"PublicPort":         {Key: "PublicPort", Type: "number", Value: "8211"},
		"bShowPlayerList":    {Key: "bShowPlayerList", Type: "bool", Value: true},
	}
	if len(opts) != len(want) {
		t.Fatalf("got %d options, want %d: %+v", len(opts), len(want), opts)
	}
	for _, o := range opts {
		if w := want[o.Key]; w != o {
			t.Errorf("%s = %+v, want %+v", o.Key, o, w)
		}
	}
}

func TestRoundTrip(t *testing.T) {
	opts, _ := Parse(sample)
	out, err := Render(sample, opts)
	if err != nil {
		t.Fatal(err)
	}
	if out != sample {
		t.Fatalf("round trip changed the file:\n%q\n%q", sample, out)
	}
}

func TestRenderEdits(t *testing.T) {
	opts, _ := Parse(sample)
	for i := range opts {
		switch opts[i].Key {
		case "bIsPvP":
			opts[i].Value = true
		case "ServerName":
			opts[i].Value = `New "Name"`
		}
	}
	out, err := Render(sample, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "bIsPvP=True") || !strings.Contains(out, `ServerName="New Name"`) {
		t.Fatalf("edits missing: %s", out)
	}
	if v, ok := Get(out, "ServerName"); !ok || v != "New Name" {
		t.Fatalf("Get = %q %v", v, ok)
	}
}

func TestRenderRejectsBadInput(t *testing.T) {
	cases := []Option{
		{Key: "bad key", Type: "string", Value: "x"},
		{Key: "PublicPort", Type: "number", Value: "eighty"},
		{Key: "ServerName", Type: "string", Value: "two\nlines"},
		{Key: "CrossplayPlatforms", Type: "raw", Value: "(Steam"},
	}
	for _, c := range cases {
		if _, err := Render(sample, []Option{c}); err == nil {
			t.Errorf("expected error for %+v", c)
		}
	}
	if _, err := Parse("[nothing here]"); err != ErrNoOptions {
		t.Fatalf("expected ErrNoOptions, got %v", err)
	}
}

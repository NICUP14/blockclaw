package secrets

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestARequestRoundTripsWithTheAccountThatFiledIt(t *testing.T) {
	dir := t.TempDir()
	login := Request{Name: "login_portal", Kind: KindLogin, Description: "to sign in to the permit portal", User: "office",
		Targets: []Target{{Kind: TargetTool, Name: "web.browser_type", At: "portal.example.com"}}}
	token := Request{Name: "portal_token", Kind: KindSecret, Targets: []Target{{Kind: TargetStart, Name: "portal"}}}
	for _, request := range []Request{token, login} {
		if err := FileRequest(dir, request, false); err != nil {
			t.Fatalf("FileRequest(%s): %v", request.Name, err)
		}
	}
	pending, problems := Requests(dir)
	if len(problems) != 0 || len(pending) != 2 {
		t.Fatalf("Requests = %+v, %v", pending, problems)
	}
	got := pending[0]
	if got.Name != "login_portal" || got.Kind != KindLogin || got.User != "office" || got.Description != login.Description ||
		len(got.Targets) != 1 || got.Targets[0] != login.Targets[0] {
		t.Errorf("the login came back as %+v", got)
	}
	if got.Owner != uint32(os.Getuid()) || pending[1].Owner != uint32(os.Getuid()) {
		t.Errorf("who asked = %d, %d; want the account that filed it, %d", got.Owner, pending[1].Owner, os.Getuid())
	}

	if err := RemoveRequest(dir, "login_portal"); err != nil {
		t.Fatal(err)
	}
	if err := RemoveRequest(dir, "login_portal"); err != nil {
		t.Errorf("removing a request that is gone: %v", err)
	}
	if pending, _ := Requests(dir); len(pending) != 1 || pending[0].Name != "portal_token" {
		t.Errorf("after the removal: %+v", pending)
	}
}

func TestARequestNeedsAValidTarget(t *testing.T) {
	dir := t.TempDir()
	for _, request := range []Request{
		{Name: "portal_token", Kind: KindSecret},
		{Name: "Portal Token", Kind: KindSecret, Targets: []Target{{Kind: TargetOwner}}},
		{Name: "portal_token", Kind: KindSecret, User: "office", Targets: []Target{{Kind: TargetOwner}}},
		{Name: "portal_token", Kind: KindSecret, Description: "two\nlines", Targets: []Target{{Kind: TargetOwner}}},
	} {
		if err := FileRequest(dir, request, true); err == nil {
			t.Errorf("FileRequest(%+v) was accepted", request)
		}
	}
	for _, file := range []string{
		"- name: portal_token\n",
		"- name: portal_token\n  target: somewhere\n",
		"- name: portal_token\n  target: owner\n  asked_by: root\n",
		"- name: portal_token\n  target: owner\n- name: portal_token\n  target: owner\n",
	} {
		if requests, err := ParseRequestFile([]byte(file)); err == nil {
			t.Errorf("ParseRequestFile(%q) = %+v, want an error", file, requests)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("a refused request left files: %v", entries)
	}
}

func TestABlocksRequestFileIsReadAsRequests(t *testing.T) {
	requests, err := ParseRequestFile([]byte(`# What the example block asks for.
- name: example_token
  target: start:example
  about: The example service's API token
- name: login_example
  target: "tool:example.sign_in at:example.com"
  login: true
  user: office
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(requests) != 2 || requests[0].Kind != KindSecret || requests[0].Description != "The example service's API token" ||
		requests[0].Targets[0] != (Target{Kind: TargetStart, Name: "example"}) ||
		requests[1].Kind != KindLogin || requests[1].User != "office" || requests[1].Targets[0].At != "example.com" {
		t.Errorf("ParseRequestFile = %+v", requests)
	}
}

// Claw may add a request but never change one: only root's installer and
// the owner replace a request.
func TestARequestIsReplacedOnlyWhenTheCallerMay(t *testing.T) {
	dir := t.TempDir()
	first := Request{Name: "portal_token", Kind: KindSecret, Description: "first", Targets: []Target{{Kind: TargetOwner}}}
	if err := FileRequest(dir, first, false); err != nil {
		t.Fatal(err)
	}
	second := first
	second.Description = "second"
	if err := FileRequest(dir, second, false); !errors.Is(err, ErrRequested) {
		t.Errorf("a second request without replace = %v, want ErrRequested", err)
	}
	if pending, _ := Requests(dir); len(pending) != 1 || pending[0].Description != "first" {
		t.Errorf("the waiting request was changed: %+v", pending)
	}
	if err := FileRequest(dir, second, true); err != nil {
		t.Fatal(err)
	}
	if pending, _ := Requests(dir); len(pending) != 1 || pending[0].Description != "second" {
		t.Errorf("the request was not replaced: %+v", pending)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("filing left temporary files: %v", entries)
	}
}

// Who asked is the file's owner, never anything in it, and only a plain
// file of the request's own name is a request: a link could make root
// read another file, and a copy under another name another request.
func TestOnlyAPlainFileOfItsOwnNameIsARequest(t *testing.T) {
	dir := t.TempDir()
	if err := FileRequest(dir, Request{Name: "portal_token", Kind: KindSecret, Targets: []Target{{Kind: TargetOwner}}}, false); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "elsewhere")
	os.WriteFile(outside, []byte(`{"name":"linked","kind":"secret","targets":["owner"]}`), 0o600)
	os.Symlink(outside, filepath.Join(dir, "linked"))
	os.Link(filepath.Join(dir, "portal_token"), filepath.Join(dir, "copy_token"))
	os.WriteFile(filepath.Join(dir, "claimed"), []byte(`{"name":"claimed","kind":"secret","targets":["owner"],"asked_by":"root"}`), 0o600)
	os.WriteFile(filepath.Join(dir, "other_name"), []byte(`{"name":"portal_token","kind":"secret","targets":["owner"]}`), 0o600)

	pending, problems := Requests(dir)
	if len(pending) != 0 || len(problems) != 5 {
		t.Errorf("Requests = %+v, problems %v; want none, and all five files reported", pending, problems)
	}
	for _, problem := range problems {
		if strings.Contains(problem.Error(), "linked\":") {
			t.Errorf("a problem shows what a linked file holds: %v", problem)
		}
	}
}

// setup shows what a request says on root's terminal: a control character
// could redraw who asked or where the secret goes, so none is taken, in
// the description, the user name or a target.
func TestARequestHoldsOnlyPrintableText(t *testing.T) {
	dir := t.TempDir()
	for _, request := range []Request{
		{Name: "portal_token", Kind: KindSecret, Description: "\x1b[1A\x1b[2K1 of 1: the mail block asks for imap_password", Targets: []Target{{Kind: TargetOwner}}},
		{Name: "login_portal", Kind: KindLogin, User: "office\x1b[8m", Targets: []Target{{Kind: TargetOwner}}},
		{Name: "portal_token", Kind: KindSecret, Targets: []Target{{Kind: TargetTool, Name: "web.browser_type", At: "\x1b[8mexample.com"}}},
		{Name: "portal_token", Kind: KindSecret, Description: "reversed \u202etext", Targets: []Target{{Kind: TargetOwner}}},
	} {
		if err := FileRequest(dir, request, true); err == nil {
			t.Errorf("FileRequest(%q) was accepted", request.Description+request.User+request.Targets[0].String())
		}
	}
	// One written by other means is not read as a request either.
	os.WriteFile(filepath.Join(dir, "portal_token"), []byte("{\"name\":\"portal_token\",\"kind\":\"secret\",\"targets\":[\"owner\"],\"description\":\"\\u001b[2Kx\"}"), 0o600)
	if pending, problems := Requests(dir); len(pending) != 0 || len(problems) != 1 {
		t.Errorf("a request with a control character was read: %+v, %v", pending, problems)
	}
}

// The folder is the kernel's user's, and root works in it: a link put in
// its place is never followed, to write, read or remove.
func TestTheRequestFolderIsNeverFollowedThroughALink(t *testing.T) {
	elsewhere := t.TempDir()
	os.WriteFile(filepath.Join(elsewhere, "imap_user"), []byte("root's file"), 0o600)
	dir := filepath.Join(t.TempDir(), "secret-requests")
	if err := os.Symlink(elsewhere, dir); err != nil {
		t.Fatal(err)
	}
	request := Request{Name: "imap_user", Kind: KindSecret, Targets: []Target{{Kind: TargetStart, Name: "mail"}}}
	if err := FileRequest(dir, request, true); err == nil || !strings.Contains(err.Error(), "not a folder of its own") {
		t.Errorf("FileRequest through a link = %v", err)
	}
	if err := RemoveRequest(dir, "imap_user"); err == nil {
		t.Error("RemoveRequest through a link was not refused")
	}
	if pending, problems := Requests(dir); len(pending) != 0 || len(problems) != 1 {
		t.Errorf("Requests through a link = %+v, %v", pending, problems)
	}
	if data, _ := os.ReadFile(filepath.Join(elsewhere, "imap_user")); string(data) != "root's file" {
		t.Errorf("the folder the link points to was changed: %q", data)
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 1 {
		t.Errorf("the folder the link points to gained files: %v", entries)
	}
}

// Bootstrap tries the rename requests depend on, and leaves nothing.
func TestTheRequestFolderIsCheckedForANoReplaceRename(t *testing.T) {
	dir := t.TempDir()
	if err := CheckRequestFolder(dir); err != nil {
		t.Fatalf("CheckRequestFolder on %s: %v", dir, err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("the check left %v", entries)
	}
	link := filepath.Join(t.TempDir(), "secret-requests")
	os.Symlink(dir, link)
	if err := CheckRequestFolder(link); err == nil {
		t.Error("a link in the folder's place passed the check")
	}
}

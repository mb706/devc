package gitx

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCheckUpdate(t *testing.T) {
	const z, a, b = "0000000000000000000000000000000000000000", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	prot := []string{"main", "release/*"}
	for _, c := range []struct {
		ref, old, new string
		ok            bool
		msg           string
	}{
		{"refs/heads/feature", z, a, true, ""},                    // create
		{"refs/heads/feature", a, b, true, ""},                    // update, fast-forward or not
		{"refs/heads/deep/name", z, a, true, ""},                  // slashes
		{"refs/heads/feature", a, z, false, "deleting branches"},  // delete
		{"refs/heads/main", a, b, false, "protected"},             // protected
		{"refs/heads/release/1", z, a, false, "protected"},        // protected by a glob
		{"refs/heads/-evil", z, a, false, "invalid branch name"},  // option-like
		{"refs/heads/a..b", z, a, false, "invalid branch name"},   // git's rules
		{"refs/heads/x.lock", z, a, false, "invalid branch name"}, //
		{"refs/heads/HEAD", z, a, false, "invalid branch name"},   // devc's limits
		{"refs/heads/ünï", z, a, false, "invalid branch name"},    //
		{"refs/tags/v1", z, a, true, ""},                          // create a tag
		{"refs/tags/v1", a, b, false, "not moved"},                // move a tag
		{"refs/tags/v1", a, z, false, "deleting tags"},            // delete a tag
		{"refs/tags/-x", z, a, false, "invalid tag name"},         //
		{"refs/devc/x", z, a, false, "only branches"},             // devc's namespace
		{"refs/devc/bank/main/1", z, a, false, "only branches"},   //
		{"refs/remotes/github/main", z, a, false, "only branches"},
		{"refs/notes/commits", z, a, false, "only branches"},
		{"HEAD", z, a, false, "malformed"},
		{"refs/heads/x y", z, a, false, "malformed"},
		{"refs/heads/x", "nothex", a, false, "malformed"},
		{"refs/heads/x", z, a[:39], false, "malformed"},
		{"refs/heads/x", z, strings.Repeat("a", 64), false, "malformed"}, // lengths differ
	} {
		err := CheckUpdate(c.ref, c.old, c.new, prot, nil)
		if c.ok != (err == nil) || (err != nil && (!errors.Is(err, ErrPolicy) || !strings.Contains(err.Error(), c.msg))) {
			t.Errorf("CheckUpdate(%q, %s, %s) = %v", c.ref, c.old[:4], c.new[:min(4, len(c.new))], err)
		}
	}
	// git's own check is consulted for branches.
	if err := CheckUpdate("refs/heads/ok", z, a, nil, func(string) error { return errors.New("no") }); err == nil {
		t.Error("the branch check was not used")
	}
	// A malformed glob protects everything (fail closed).
	if err := CheckUpdate("refs/heads/any", z, a, []string{"["}, nil); err == nil {
		t.Error("a malformed protected pattern let a push through")
	}
}

func TestParseHookInput(t *testing.T) {
	const z, a = "0000000000000000000000000000000000000000", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	got, err := ParseHookInput(strings.NewReader(z + " " + a + " refs/heads/x\n\n" + a + " " + z + " refs/tags/t\n"))
	if err != nil || len(got) != 2 || got[0].Ref != "refs/heads/x" || got[1].New != z {
		t.Errorf("%+v %v", got, err)
	}
	for _, bad := range []string{
		"x y refs/heads/x\n", z + " " + a + "\n", z + " " + a + " refs/heads/x extra\n", z + " " + a + " notaref\n",
		z + " " + a + " refs/heads/" + strings.Repeat("x", 5000) + "\n",
	} {
		if _, err := ParseHookInput(strings.NewReader(bad)); err == nil {
			t.Errorf("accepted %q", bad[:min(60, len(bad))])
		}
	}
}

func TestServeCall(t *testing.T) {
	h := &Host{HooksDir: "/s/local/git/no-hooks"}
	up, err := ServeCall("/s/relay/p.git", ServiceUploadPack, "/s/local/git/relay-hooks", nil, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	cmd, err := h.Cmd(up)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(cmd.Args, " ")
	if !strings.Contains(joined, "core.hooksPath=/s/local/git/no-hooks") || !strings.Contains(joined, "-c uploadpack.hideRefs=refs/devc upload-pack --strict") ||
		!strings.HasSuffix(joined, " /s/relay/p.git") || cmd.Dir != "/" || !slices.Contains(cmd.Env, "GIT_CONFIG_GLOBAL=/dev/null") {
		t.Errorf("upload-pack: %q in %q env %q", cmd.Args, cmd.Dir, cmd.Env)
	}
	rp, _ := ServeCall("/s/relay/p.git", ServiceReceivePack, "/s/local/git/relay-hooks", []string{EnvRelayProject + "=r/p"}, nil, 2<<30)
	cmd, err = h.Cmd(rp)
	if err != nil {
		t.Fatal(err)
	}
	joined = strings.Join(cmd.Args, " ")
	for _, want := range []string{"core.hooksPath=/s/local/git/relay-hooks", "receive.hideRefs=refs/devc", "receive.hideRefs=refs/remotes",
		"receive.denyDeletes=true", "receive.autogc=false", "receive.fsckObjects=true", "receive.maxInputSize=2147483648", "receive.unpackLimit=1",
		"transfer.unpackLimit=1", "receive-pack /s/relay/p.git"} {
		if !strings.Contains(joined, want) {
			t.Errorf("receive-pack lacks %q: %q", want, cmd.Args)
		}
	}
	if strings.Contains(joined, "no-hooks") || !slices.Contains(cmd.Env, EnvRelayProject+"=r/p") || !slices.Contains(cmd.Unset, "GIT_*") {
		t.Errorf("receive-pack: %q env %q", cmd.Args, cmd.Env)
	}
	if _, err := ServeCall("/s/relay/p.git", "upload-archive", "/h", nil, nil, 0); err == nil {
		t.Error("accepted another service")
	}
	if _, err := ServeCall("/s/relay/p.git", ServiceReceivePack, "rel", nil, nil, 0); err == nil {
		t.Error("accepted a relative hooks directory")
	}
	if _, err := h.Cmd(Call{Relay: "/r.git", Args: []string{"log"}, Config: []string{"-x=1"}}); err == nil {
		t.Error("accepted an option as a setting")
	}
	// Background upstream commands: no prompts, no askpass, no terminal.
	bg := &Host{HooksDir: "/h", Background: true, Terminal: true}
	cmd, _ = bg.Cmd(Call{Relay: "/r.git", Args: []string{"fetch", "github"}, Mode: Upstream})
	if !cmd.Setsid || !slices.Contains(cmd.Env, "GIT_TERMINAL_PROMPT=0") || !slices.Contains(cmd.Unset, "SSH_ASKPASS") || !slices.Contains(cmd.Unset, "GIT_DIR") {
		t.Errorf("background upstream: setsid %v env %q unset %q", cmd.Setsid, cmd.Env, cmd.Unset)
	}
}

func TestEnsureRelayHooks(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "hooks")
	if err := EnsureRelayHooks(dir, "/usr/bin/devc"); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "pre-receive"), []byte("#!/bin/sh\n"), 0o755)
	os.Remove(filepath.Join(dir, HookUpdate))
	os.Symlink("/elsewhere", filepath.Join(dir, HookUpdate+".tmp"))
	if err := EnsureRelayHooks(dir, "/opt/devc2"); err != nil {
		t.Fatal(err)
	}
	des, _ := os.ReadDir(dir)
	var names []string
	for _, de := range des {
		names = append(names, de.Name())
		if target, err := os.Readlink(filepath.Join(dir, de.Name())); err != nil || target != "/opt/devc2" {
			t.Errorf("%s -> %q %v", de.Name(), target, err)
		}
	}
	if !slices.Equal(names, []string{HookPostReceive, HookPreReceive, HookUpdate}) {
		t.Errorf("hooks directory holds %q", names)
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Errorf("mode %v", fi.Mode())
	}
	if err := EnsureRelayHooks(dir, "devc"); err == nil {
		t.Error("accepted a relative executable")
	}
}

// TestRecordPush checks that what a push through the relay service
// records fits banking (finding B8): a later bank neither reverts nor
// duplicates it, and a push of another local branch is no observation of
// the box's branch.
func TestRecordPush(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	def, err := w.svc.InitRelay(ctx, w.p)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.svc.InitBox(ctx, w.p, def); err != nil {
		t.Fatal(err)
	}
	main := filepath.Join(w.box, "main")
	zero := Zero(w.git(main, "rev-parse", "HEAD"))
	// "receive-pack": the objects and the refs reach the relay; then
	// post-receive records.
	push := func(src, dst string) PushedRef {
		old := zero
		if o, err := w.p.Relay.Refs(ctx, dst); err == nil && len(o) == 1 {
			old = o[0].OID
		}
		w.git(main, "push", "-q", w.p.Relay.Dir, "+"+src+":"+dst)
		return PushedRef{Old: old, New: w.git(main, "rev-parse", src), Ref: dst}
	}
	w.git(main, "checkout", "-q", "-b", "feature")
	os.WriteFile(filepath.Join(main, "f"), []byte("feature\n"), 0o644)
	w.git(main, "commit", "-qam", "F1")
	f1 := w.git(main, "rev-parse", "HEAD")
	w.git(main, "tag", "t1")
	rep := w.svc.RecordPush(ctx, w.p, []PushedRef{push("feature", "refs/heads/feature"), push("t1", "refs/tags/t1")})
	if len(rep.Problems) != 0 || len(rep.Branches) != 1 || rep.Branches[0].BankRef == "" || len(rep.Tags) != 1 {
		t.Fatalf("report: %+v", rep)
	}
	if s := rep.Summary(); !strings.Contains(s, "feature ("+f1[:12]+")") || !strings.Contains(s, "tag t1") {
		t.Errorf("summary %q", s)
	}
	set, _ := w.p.Relay.RefSet(ctx)
	if set.BoxTips["feature"] != f1 || set.LastBank["feature"].OID != f1 || !set.DevcTags["t1"][f1] {
		t.Errorf("after the push: boxtips %v lastbank %v devc tags %v", set.BoxTips, set.LastBank, set.DevcTags)
	}
	// Recording the same push again adds nothing.
	rep = w.svc.RecordPush(ctx, w.p, []PushedRef{{Old: f1, New: f1, Ref: "refs/heads/feature"}, {Old: zero, New: f1, Ref: "refs/tags/t1"}})
	if len(rep.Branches) != 1 || rep.Branches[0].BankRef != "" || len(rep.Tags) != 0 {
		t.Errorf("repeated push: %+v", rep)
	}
	countBank := func(b string) int {
		refs, _ := w.p.Relay.Refs(ctx, BankPrefix+b+"/")
		return len(refs)
	}
	// A bank after the push changes nothing and records nothing again.
	res, err := w.svc.Bank(ctx, w.p)
	if err != nil || len(res.Branches) != 0 || countBank("feature") != 1 || len(res.Tags) != 0 {
		t.Errorf("bank after the push: %+v %v (%d bank refs)", res, err, countBank("feature"))
	}
	// The relay advances the branch (a pull fast-forwarding it): a bank
	// keeps that, because the box has not moved feature since the push.
	ahead := w.git(w.box, "--git-dir="+w.p.Relay.Dir, "commit-tree", "-p", f1, "-m", "upstream", f1+"^{tree}")
	if err := w.p.Relay.Update(ctx, []RefUpdate{{Ref: HeadsPrefix + "feature", New: ahead, Old: f1}}); err != nil {
		t.Fatal(err)
	}
	if res, err := w.svc.Bank(ctx, w.p); err != nil || len(res.Branches) != 0 {
		t.Errorf("bank after the relay advanced: %+v %v", res, err)
	}
	if set, _ := w.p.Relay.RefSet(ctx); set.Heads["feature"] != ahead {
		t.Errorf("the bank reverted feature to %s", set.Heads["feature"])
	}
	// Another local branch pushed as "other" (the box has no local other):
	// banked, but no box tip is observed for it.
	w.git(main, "checkout", "-q", "-b", "wip")
	w.git(main, "commit", "-q", "--allow-empty", "-m", "W1")
	rep = w.svc.RecordPush(ctx, w.p, []PushedRef{push("wip", "refs/heads/other")})
	set, _ = w.p.Relay.RefSet(ctx)
	if len(rep.Branches) != 1 || rep.Branches[0].BankRef == "" || set.BoxTips["other"] != "" {
		t.Errorf("push of another branch: %+v, box tip %q", rep, set.BoxTips["other"])
	}
	// "wip:feature" while the box's own feature stays behind: no box tip
	// moves, so the next bank does not take the push back.
	w.git(main, "commit", "-q", "--allow-empty", "-m", "W2")
	push("wip", "refs/heads/feature")
	w2 := w.git(main, "rev-parse", "wip")
	w.svc.RecordPush(ctx, w.p, []PushedRef{{Old: ahead, New: w2, Ref: "refs/heads/feature"}})
	if set, _ := w.p.Relay.RefSet(ctx); set.BoxTips["feature"] != f1 {
		t.Errorf("box tip of feature moved to %s", set.BoxTips["feature"])
	}
	if res, err := w.svc.Bank(ctx, w.p); err != nil {
		t.Fatal(err)
	} else if set, _ := w.p.Relay.RefSet(ctx); set.Heads["feature"] != w2 {
		t.Errorf("the bank took the push of wip:feature back: feature %s, bank %+v", set.Heads["feature"], res.Branches)
	}
	// A branch listed in git.forward reaches the upstream.
	w.git(main, "checkout", "-q", "-b", "fwd/a")
	rep = w.svc.RecordPush(ctx, w.p, []PushedRef{push("fwd/a", "refs/heads/fwd/a")})
	if len(rep.Forwards) != 1 || rep.Forwards[0].Error != "" || w.git(w.up, "rev-parse", "fwd/a") != w2 {
		t.Errorf("forward: %+v", rep.Forwards)
	}
	if out := FormatPush(rep); !strings.Contains(out, "forwarded fwd/a to the upstream") {
		t.Errorf("format: %q", out)
	}
}

// TestPendingRecords: records the update hook wrote for a push that
// nobody settled (the daemon ended before receive-pack) count for nothing:
// neither RefSet nor the archive has them (finding X7 3). The next bank
// settles them first and removes none, also of updates git never applied
// (finding H2-01): after a crash nothing proves that git refused them.
func TestPendingRecords(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	def, err := w.svc.InitRelay(ctx, w.p)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.svc.InitBox(ctx, w.p, def); err != nil {
		t.Fatal(err)
	}
	head := w.git(filepath.Join(w.box, "main"), "rev-parse", "HEAD")
	b, err := w.svc.RecordUpdate(ctx, w.p, PushedRef{Old: Zero(head), New: head, Ref: "refs/heads/never"}, nil)
	if err != nil || b.Branch == nil || b.Branch.BankRef == "" {
		t.Fatalf("branch record: %+v %v", b, err)
	}
	tg, err := w.svc.RecordUpdate(ctx, w.p, PushedRef{Old: Zero(head), New: head, Ref: "refs/tags/never-tag"}, nil)
	if err != nil || tg.Tag == nil {
		t.Fatalf("tag record: %+v %v", tg, err)
	}
	set, err := w.p.Relay.RefSet(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := set.LastBank["never"]; ok || set.DevcTags["never-tag"] != nil || len(set.Pending) != 2 {
		t.Errorf("pending records count: last bank %v, devc tags %v, pending %v", set.LastBank, set.DevcTags, set.Pending)
	}
	arch, err := w.p.Relay.ArchiveRefs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := arch[b.Branch.BankRef]; ok {
		t.Error("a pending record is archived")
	}
	if _, ok := arch[tg.Tag.Ref]; ok {
		t.Error("a pending tag record is archived")
	}
	if _, err := w.svc.Bank(ctx, w.p); err != nil {
		t.Fatalf("bank: %v", err)
	}
	if refs, _ := w.p.Relay.Refs(ctx, PendingPrefix); len(refs) != 0 {
		t.Errorf("markers left after the bank: %v", refs)
	}
	for _, prefix := range []string{BankPrefix + "never/", DevcTagsPrefix + "never-tag/"} {
		if refs, _ := w.p.Relay.Refs(ctx, prefix); len(refs) != 1 {
			t.Errorf("records below %s after the bank: %v", prefix, refs)
		}
	}
}

// TestPendingAfterCrash: the daemon dies between receive-pack and settling
// (findings H2-01, H2-02). The box had feature at F1 (banked, the box
// tip), moved it to B and pushed it with tag t1; the update hooks recorded
// both, the feature record with an own marker, and git applied them. Then
// the upstream moved on: feature to C, a descendant of B, and t1 to
// another commit. The pull settles first: t1's record of B stays and is
// archived although the relay's t1 now differs, and the own marker moves
// the box tip to B before the pull advances feature to C, so the next
// bank keeps C instead of taking the box's unchanged B for a change. A
// push of a branch the box does not have as its own carries no box tip.
func TestPendingAfterCrash(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	def, err := w.svc.InitRelay(ctx, w.p)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.svc.InitBox(ctx, w.p, def); err != nil {
		t.Fatal(err)
	}
	main := filepath.Join(w.box, "main")
	w.git(main, "checkout", "-q", "-b", "feature")
	os.WriteFile(filepath.Join(main, "f"), []byte("F1\n"), 0o644)
	w.git(main, "commit", "-qam", "F1")
	if _, err := w.svc.Bank(ctx, w.p); err != nil {
		t.Fatal(err)
	}
	f1 := w.git(main, "rev-parse", "HEAD")
	if set, _ := w.p.Relay.RefSet(ctx); set.BoxTips["feature"] != f1 || set.Heads["feature"] != f1 {
		t.Fatalf("after the bank: heads %v, box tips %v", set.Heads, set.BoxTips)
	}
	// The push: pre-receive notes the box's heads, the update hooks
	// record, git applies (here the objects and refs arrive first, as the
	// update hook sees the objects); nothing settles.
	os.WriteFile(filepath.Join(main, "f"), []byte("B\n"), 0o644)
	w.git(main, "commit", "-qam", "B")
	b := w.git(main, "rev-parse", "HEAD")
	w.git(main, "tag", "t1")
	heads := w.svc.BoxHeads(ctx, w.p)
	if heads["feature"] != b {
		t.Fatalf("box heads %v", heads)
	}
	w.git(main, "push", "-q", w.p.Relay.Dir, "feature:refs/heads/feature", "refs/tags/t1:refs/tags/t1", "feature:refs/heads/other")
	for _, u := range []PushedRef{{Old: f1, New: b, Ref: "refs/heads/feature"}, {Old: Zero(b), New: b, Ref: "refs/tags/t1"}, {Old: Zero(b), New: b, Ref: "refs/heads/other"}} {
		if _, err := w.svc.RecordUpdate(ctx, w.p, u, heads); err != nil {
			t.Fatal(err)
		}
	}
	if set, _ := w.p.Relay.RefSet(ctx); len(set.PendingOwn) != 1 || len(set.Pending) != 3 {
		t.Fatalf("pending %v, own %v", set.Pending, set.PendingOwn)
	}
	// The upstream: feature at C on top of B, t1 at its main.
	w.git(main, "push", "-q", "file://"+w.up, "feature:refs/heads/feature")
	other := filepath.Join(w.dir, "other")
	w.git(w.dir, "clone", "-q", "-b", "feature", "file://"+w.up, other)
	os.WriteFile(filepath.Join(other, "f"), []byte("C\n"), 0o644)
	w.git(other, "commit", "-qam", "C")
	c := w.git(other, "rev-parse", "HEAD")
	w.git(other, "push", "-q", "origin", "HEAD:refs/heads/feature", "origin/main:refs/tags/t1")
	upMain := w.git(other, "rev-parse", "origin/main")

	if _, err := w.svc.Pull(ctx, w.p); err != nil {
		t.Fatalf("pull: %v", err)
	}
	set, _ := w.p.Relay.RefSet(ctx)
	if set.Heads["feature"] != c || set.UpstreamTags["t1"] != upMain {
		t.Fatalf("the pull did not move feature and t1: heads %v, tags %v", set.Heads, set.UpstreamTags)
	}
	if len(set.Pending) != 0 || !set.DevcTags["t1"][b] {
		t.Errorf("t1's record of B: pending %v, devc tags %v", set.Pending, set.DevcTags)
	}
	if arch, _ := w.p.Relay.ArchiveRefs(ctx); arch[DevcTagsPrefix+"t1/"+strconv.FormatInt(set.DevcTagNewest["t1"].Time, 10)] != b {
		t.Errorf("t1's record of B is not archived: %v", arch)
	}
	if set.BoxTips["feature"] != b || set.BoxTips["other"] != "" {
		t.Errorf("box tips after the pull: %v", set.BoxTips)
	}
	if _, err := w.svc.Bank(ctx, w.p); err != nil {
		t.Fatal(err)
	}
	if set, _ := w.p.Relay.RefSet(ctx); set.Heads["feature"] != c || !set.DevcTags["t1"][b] {
		t.Errorf("after the bank: feature %s (C %s, B %s), devc tags %v", set.Heads["feature"], c, b, set.DevcTags["t1"])
	}
}

// TestPendingJ01J02 verifies J-01 (failed boxtip update keeps the own marker
// pending and blocks subsequent ref movement) and J-02 (a preserved refused
// update occupying refs/devc/bank/main/<T>/<S> does not block banking main
// at timestamp T).
func TestPendingJ01J02(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	def, err := w.svc.InitRelay(ctx, w.p)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.svc.InitBox(ctx, w.p, def); err != nil {
		t.Fatal(err)
	}
	main := filepath.Join(w.box, "main")
	// J-02: plant a preserved record at refs/devc/bank/main/<T>/<S> where T is now.
	now := time.Unix(1_900_000_000, 0)
	w.svc.Now = func() time.Time { return now }
	head := w.git(main, "rev-parse", "HEAD")
	if err := w.p.Relay.Update(ctx, []RefUpdate{{Ref: BankPrefix + "main/1900000000/1900000000", New: head, Old: Zero(head)}}); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(main, "j02"), []byte("1\n"), 0o644)
	w.git(main, "add", "j02")
	w.git(main, "commit", "-qm", "j02")
	res, err := w.svc.Bank(ctx, w.p)
	if err != nil {
		t.Fatalf("bank blocked by preserved D/F bank ref (J-02): %v", err)
	}
	if len(res.Branches) != 1 || res.Branches[0].BankRef != BankPrefix+"main/1900000001" {
		t.Fatalf("bank branch = %+v, want BankRef %s", res.Branches, BankPrefix+"main/1900000001")
	}

	// J-01: push new commit B with own marker, lock refs/devc/boxtip/main,
	// and verify settlement keeps the own marker pending and Pull refuses.
	os.WriteFile(filepath.Join(main, "j01"), []byte("B\n"), 0o644)
	w.git(main, "add", "j01")
	w.git(main, "commit", "-qm", "B")
	b := w.git(main, "rev-parse", "HEAD")
	heads := w.svc.BoxHeads(ctx, w.p)
	w.git(main, "push", "-q", w.p.Relay.Dir, "main:refs/heads/main")
	if _, err := w.svc.RecordUpdate(ctx, w.p, PushedRef{Old: head, New: b, Ref: "refs/heads/main"}, heads); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(w.p.Relay.Dir, "refs", "devc", "boxtip", "main.lock")
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockPath, []byte("lock"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Pull(ctx, w.p); err == nil {
		t.Fatal("Pull succeeded despite blocked box-tip settlement (J-01)")
	}
	if set, _ := w.p.Relay.RefSet(ctx); len(set.PendingOwn) != 1 {
		t.Fatalf("own marker was dropped despite failed boxtip update: %v", set.PendingOwn)
	}
	// Once the stale lock is gone, settlement completes and records boxtip B.
	_ = os.Remove(lockPath)
	if _, err := w.svc.Pull(ctx, w.p); err != nil {
		t.Fatalf("Pull after removing lock: %v", err)
	}
	if set, _ := w.p.Relay.RefSet(ctx); set.BoxTips["main"] != b || len(set.PendingOwn) != 0 {
		t.Fatalf("after recovery: boxtip=%q want %q, pendingOwn=%v", set.BoxTips["main"], b, set.PendingOwn)
	}
}

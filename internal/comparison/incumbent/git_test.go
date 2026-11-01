package incumbent

import "testing"

func TestParseGitCountObjectsGarbage(t *testing.T) {
	out := "warning: garbage found: /r/.git/objects/pack/tmp_pack_A\n" +
		"warning: no corresponding .idx: /r/.git/objects/pack/.tmp-1-pack-ab.pack\n" +
		"count: 3\nsize: 12\nin-pack: 9\npacks: 1\nsize-pack: 4\nprune-packable: 0\ngarbage: 2\nsize-garbage: 7\n"
	set, err := Parse(IDGitCountObjectsGarbage, "git-pack-garbage", []byte(out))
	if err != nil {
		t.Fatal(err)
	}
	if set.EligibleCount != 2 || !set.EligiblePaths.Complete || len(set.EligiblePaths.Paths) != 2 || set.EligiblePaths.Paths[0] != "/r/.git/objects/pack/.tmp-1-pack-ab.pack" {
		t.Fatalf("set = %+v", set)
	}
	if set, err := Parse(IDGitCountObjectsGarbage, "c", []byte("count: 0\ngarbage: 0\n")); err != nil || set.EligibleCount != 0 || !set.EligiblePaths.Complete {
		t.Fatalf("an empty store must be an observation of zero: %+v %v", set, err)
	}
	for name, bad := range map[string]string{
		"empty":           "",
		"no total":        "count: 0\n",
		"disagrees":       "warning: garbage found: /r/.git/objects/pack/x\ngarbage: 2\n",
		"unknown warning": "warning: something else: /r/x\ngarbage: 0\n",
		"fatal":           "fatal: not a git repository\n",
		"relative":        "warning: garbage found: .git/objects/pack/x\ngarbage: 1\n",
		"two dirs":        "warning: garbage found: /r/.git/objects/pack/x\nwarning: garbage found: /s/.git/objects/pack/y\ngarbage: 2\n",
		"unknown count":   "garbage: 0\nloose-bytes: 9\n",
	} {
		if _, err := Parse(IDGitCountObjectsGarbage, "c", []byte(bad)); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
	if _, err := Parse(IDGitCountObjectsGarbage, "", []byte(out)); err == nil {
		t.Error("a class is required")
	}
}

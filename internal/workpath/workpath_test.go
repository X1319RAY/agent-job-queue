package workpath

import "testing"

func TestWithin(t *testing.T) {
	cases := []struct {
		wd    string
		roots []string
		want  bool
	}{
		{"/home/me/work", []string{"/home/me/work"}, true},
		{"/home/me/work/a/b", []string{"/home/me/work/"}, true},
		{"/home/me/workshop", []string{"/home/me/work"}, false},
		{"/home/me/work/../etc", []string{"/home/me/work"}, false},
		{"/Home/me/work", []string{"/home/me/work"}, false},
		{`C:\ajq\work\repo`, []string{`C:\ajq\work`}, true},
		{`c:\AJQ\WORK`, []string{`C:/ajq/work`}, true},
		{`C:\ajq\workshop`, []string{`C:\ajq\work`}, false},
		{`D:\ajq\work`, []string{`C:\ajq\work`}, false},
		{`C:\ajq\work`, []string{"/home/me/work"}, false},
		{"/home/me/work", []string{`C:\ajq\work`}, false},
		{`\\nas\share\x`, []string{`\\NAS\share`}, true},
		{"relative/path", []string{"/"}, false},
		{"/anything", []string{"/"}, true},
	}
	for _, c := range cases {
		if got := Within(c.wd, c.roots); got != c.want {
			t.Errorf("Within(%q, %q) = %v, want %v", c.wd, c.roots, got, c.want)
		}
	}
}

func TestIsAbs(t *testing.T) {
	for p, want := range map[string]bool{`C:\x`: true, "c:/x": true, `\\nas\s`: true, "/x": true, "x": false, "C:x": false, "": false} {
		if IsAbs(p) != want {
			t.Errorf("IsAbs(%q) = %v", p, !want)
		}
	}
}

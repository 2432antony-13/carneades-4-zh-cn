// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func reviewExample(name string) string {
	return filepath.Join("..", "..", "..", "examples", "AGs", "YAML", "zh-CN", name+".yml")
}

func reviewRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestReviewGrounded(t *testing.T) {
	// Handwritten expectations, independent of the fixtures' tests blocks.
	for _, tc := range []struct {
		name    string
		labels  map[string]string
		weights [2]float64
		status  string
	}{
		{"预约支持", map[string]string{"retain": "in", "release": "out"}, [2]float64{1, 0}, "接受 retain"},
		{"预约反对", map[string]string{"retain": "out", "release": "in"}, [2]float64{0, 1}, "接受 release"},
		{"预约缺口", map[string]string{"retain": "out", "release": "out"}, [2]float64{0, 0}, "没有立场获得有效支持"},
		{"预约并列", map[string]string{"retain": "out", "release": "out"}, [2]float64{1, 1}, "支持权重并列，均未被接受"},
		{"电子数据真实性", map[string]string{"authentic": "in", "not_authentic": "out"}, [2]float64{0, 1}, "接受 authentic"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := reviewRead(t, reviewExample(tc.name))
			r, err := evaluateReview(b)
			if err != nil {
				t.Fatal(err)
			}
			if r.Semantics != "CAES grounded" || r.Issues[0].Status != tc.status || len(r.Statements) != 5 || len(r.Arguments) != 2 {
				t.Fatalf("wrong model: %+v", r)
			}
			for id, want := range tc.labels {
				if got := r.Statements[id].Label; got != want {
					t.Fatalf("%s: %s, want %s", id, got, want)
				}
			}
			for i, want := range tc.weights {
				if r.Arguments[i].Weight != want {
					t.Fatalf("wrong weight: %+v", r.Arguments[i])
				}
			}
			if tc.name == "预约并列" {
				want := []reviewTrial{
					{"booking", []reviewChange{{"booking", "in", "out"}, {"release", "out", "in"}}},
					{"arrival", []reviewChange{{"arrival", "in", "out"}, {"release", "out", "in"}}},
					{"cancel", []reviewChange{{"cancel", "in", "out"}, {"retain", "out", "in"}}},
				}
				if !reflect.DeepEqual(r.Trials, want) {
					t.Fatalf("independent trials: %+v", r.Trials)
				}
			}
		})
	}
}

func TestReviewRejects(t *testing.T) {
	src := string(reviewRead(t, reviewExample("预约支持")))
	for _, tc := range []struct{ old, new, message string }{
		{"[booking, arrival]", "[booking, ghost]", "arguments.keep.premises[1]"},
		{"conclusion: retain", "conclusion: ghost", "arguments.keep.conclusion"},
		{"[retain, release]", "[ghost, release]", "issues.seat.positions[0]"},
		{"[retain, release]", "[retain, retain]", "重复引用"},
		{"[booking, arrival]", "[booking, booking]", "重复引用"},
		{"assumptions: [booking, arrival]", "assumptions: [ghost]", "assumptions[0]"},
		{"assumptions: [booking, arrival]", "assumptions: [retain, release]", "互斥立场"},
		{"in: [booking, arrival, retain]", "in: [booking, arrival, ghost]", "tests.in[2]"},
		{"out: [cancel, release]", "out: [cancel, release, retain]", "同时出现"},
		{"out: [cancel, release]", "out: [cancel]", "release 缺少预期"},
		{"assumptions: [booking, arrival]", "assumptions: [booking]", "retain 预期 in，实际 out"},
		{"standard: PE", "standard: CCE", "standard: PE"},
		{"standard: PE", "standard: PE\n    standard: PE", "解析失败"},
		{"tests:", "unknown: 1\ntests:", "解析失败"},
		{"booking: 收到预约确认单。", "booking: ''", "statements.booking"},
		{"收到预约确认单。", strings.Repeat("汉", 513), "超过 512"},
		{"arguments:", "  another: {positions: [retain, release], standard: PE}\narguments:", "已属于争点"},
		{"premises: [cancel]", "premises: []", "非空 premises"},
		{"conclusion: release", "conclusion: release\n    scheme: cumulative", "解析失败"},
		{"tests:", "---\ntests:", "一份 YAML"},
	} {
		t.Run(tc.message, func(t *testing.T) {
			test := strings.Replace(src, tc.old, tc.new, 1)
			if test == src {
				t.Fatal("stale fixture")
			}
			if _, err := reviewFiles([]byte(test)); err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("want %s: %v", tc.message, err)
			}
		})
	}
	for _, b := range [][]byte{nil, {0xff}, bytes.Repeat([]byte(" "), reviewLimit+1)} {
		if _, err := reviewFiles(b); err == nil {
			t.Fatal("invalid input accepted")
		}
	}
}

func TestReviewUndecidedAndEscaping(t *testing.T) {
	b := []byte(`
meta: {title: '<img src=x onerror=alert(1)>'}
statements: {p: '<script>1</script>', q: 另一立场}
issues: {debate: {positions: [p, q], standard: PE}}
arguments: {cycle: {premises: [p], conclusion: p}}
tests: {undecided: [p], out: [q]}
`)
	files, err := reviewFiles(b)
	if err != nil {
		t.Fatal(err)
	}
	html := string(files[2].data)
	if strings.Contains(html, "<script") || strings.Contains(html, "<img") || !strings.Contains(html, "&lt;script&gt;") || !strings.Contains(html, "存在未决立场") {
		t.Fatal("unsafe or misleading HTML")
	}
}

// Run the real CLI dispatch in a child; os.Exit(1) must be observable.
func TestReviewCLI(t *testing.T) {
	if len(os.Args) > 3 && os.Args[2] == "--" && os.Args[3] == "review" {
		os.Args = append([]string{os.Args[0]}, os.Args[3:]...)
		main()
		return
	}
	cli := func(ok bool, args ...string) {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestReviewCLI$", "--", "review"}, args...)...)
		output, err := cmd.CombinedOutput()
		if ok && err != nil {
			t.Fatalf("%v: %v %s", args, err, output)
		}
		if !ok && (cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 || !bytes.Contains(output, []byte("复核失败"))) {
			t.Fatalf("expected CLI rejection: %v %v %s", args, err, output)
		}
	}
	root := t.TempDir()
	out := filepath.Join(root, "有效 01")
	src := reviewExample("预约支持")
	cli(true, "-out", out, src)
	cli(true, "-verify", out)
	files, err := reviewFiles(reviewRead(t, src))
	if err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(root, "bad.yml")
	change := func(path string, b []byte) {
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	change(bad, bytes.Replace(files[0].data, []byte("assumptions: [booking, arrival]"), []byte("assumptions: [booking]"), 1))
	other := filepath.Join(root, "新结果")
	cli(false, "-out", other, bad)
	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Fatal("bad input created a result")
	}
	cli(false, "-out", out, reviewExample("预约反对"))
	cli(false, "-out", out, bad)
	cli(false, "-out", filepath.Join(out, "badchild"), src)
	cli(false, "-out", src, src)
	cli(false, "-verify", out, "-out", other)
	cli(false)
	if err := compareReview(out, files); err != nil {
		t.Fatal("changed previous result", err)
	}
	cli(true, "-out", other, reviewExample("预约反对"))
	cli(true, "-verify", other)
	cli(true, "-verify", out)
	for _, f := range files {
		path := filepath.Join(out, f.name)
		corrupted := append([]byte{}, f.data...)
		corrupted[0] ^= 1
		change(path, corrupted)
		cli(false, "-verify", out)
		change(path, f.data)
	}
	cli(true, "-verify", out)
	extra := filepath.Join(out, "extra")
	change(extra, nil)
	cli(false, "-verify", out)
	incomplete := filepath.Join(root, "incomplete")
	if err := os.Mkdir(incomplete, 0700); err != nil {
		t.Fatal(err)
	}
	change(filepath.Join(incomplete, "input.yml"), files[0].data)
	cli(false, "-verify", incomplete)
	cli(false, "-out", incomplete, src)
}

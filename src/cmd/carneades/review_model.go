// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package main

import (
	"bytes"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/carneades/carneades-4/src/common"
	"github.com/carneades/carneades-4/src/engine/caes"
	native "github.com/carneades/carneades-4/src/engine/caes/encoding/yaml"
	"github.com/carneades/carneades-4/src/engine/validation"
	yaml "gopkg.in/yaml.v2"
)

// A closed teaching subset, not a second implementation of CAES semantics.
type reviewInput struct {
	Meta       struct{ Title, Note string }
	Statements map[string]string
	Issues     map[string]struct {
		Positions []string
		Standard  string
	}
	Arguments map[string]struct {
		Premises   []string
		Conclusion string
	}
	Assumptions []string
	Tests       struct{ In, Out, Undecided []string }
}

const reviewLimit = 128 << 10

var reviewID = regexp.MustCompile("^[a-z][a-z0-9_]{0,63}$")

func reviewKeys[T any](m map[string]T) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func decodeReview(data []byte) (*reviewInput, error) {
	if len(data) > reviewLimit || !utf8.Valid(data) {
		return nil, fmt.Errorf("只支持不超过 128 KiB 的 UTF-8 YAML")
	}
	d := yaml.NewDecoder(bytes.NewReader(data))
	d.SetStrict(true)
	var m reviewInput
	if err := d.Decode(&m); err != nil {
		return nil, fmt.Errorf("教学 YAML 解析失败：%w", err)
	}
	if err := d.Decode(new(reviewInput)); err != io.EOF {
		return nil, fmt.Errorf("每次只能读取一份 YAML 文档，请检查尾部")
	}
	if len(m.Statements) == 0 || len(m.Statements) > 100 || len(m.Arguments) == 0 || len(m.Arguments) > 100 ||
		len(m.Issues) == 0 || len(m.Issues) > 20 || len(m.Assumptions) > 16 {
		return nil, fmt.Errorf("需要 1–100 条陈述、1–100 条论证、1–20 个争点，假设不超过 16 条")
	}
	return &m, nil
}

// Check references before import: native import normalizes identifiers and
// collapses conflicting expected labels into a single map entry.
func (m *reviewInput) check() (map[string]string, error) {
	for _, id := range reviewKeys(m.Statements) {
		if utf8.RuneCountInString(m.Statements[id]) > 512 {
			return nil, fmt.Errorf("statements.%s：单条陈述超过 512 个字符", id)
		}
		if !reviewID.MatchString(id) || strings.TrimSpace(m.Statements[id]) == "" {
			return nil, fmt.Errorf("statements.%s：标识不合规或缺少陈述文本", id)
		}
	}
	refs := func(path string, ids []string) error {
		seen := map[string]bool{}
		for i, id := range ids {
			if _, ok := m.Statements[id]; !ok {
				return fmt.Errorf("%s[%d]：缺少声明 statements.%s", path, i, id)
			}
			if seen[id] {
				return fmt.Errorf("%s[%d]：重复引用 %s", path, i, id)
			}
			seen[id] = true
		}
		return nil
	}
	if err := refs("assumptions", m.Assumptions); err != nil {
		return nil, err
	}
	assumed := caes.SliceToMap(m.Assumptions)
	positionOf := map[string]string{}
	for _, id := range reviewKeys(m.Issues) {
		x := m.Issues[id]
		if !reviewID.MatchString(id) || len(x.Positions) < 2 || x.Standard != "PE" {
			return nil, fmt.Errorf("issues.%s：请检查标识、至少两个立场和显式 standard: PE", id)
		}
		if err := refs("issues."+id+".positions", x.Positions); err != nil {
			return nil, err
		}
		first := ""
		for _, p := range x.Positions {
			if other := positionOf[p]; other != "" {
				return nil, fmt.Errorf("issues.%s：%s 已属于争点 %s", id, p, other)
			}
			positionOf[p] = id
			if assumed[p] {
				if first != "" {
					return nil, fmt.Errorf("issues.%s：互斥立场 %s 和 %s 不能同时作为 assumptions", id, first, p)
				}
				first = p
			}
		}
	}
	for _, id := range reviewKeys(m.Arguments) {
		a := m.Arguments[id]
		if !reviewID.MatchString(id) || len(a.Premises) == 0 || len(a.Premises) > 12 {
			return nil, fmt.Errorf("arguments.%s：请检查标识和非空 premises（最多 12 项）", id)
		}
		if err := refs("arguments."+id+".premises", a.Premises); err != nil {
			return nil, err
		}
		if _, ok := m.Statements[a.Conclusion]; !ok {
			return nil, fmt.Errorf("arguments.%s.conclusion：缺少声明 statements.%s", id, a.Conclusion)
		}
	}
	expected := map[string]string{}
	for _, group := range []struct {
		label string
		ids   []string
	}{{"in", m.Tests.In}, {"out", m.Tests.Out}, {"undecided", m.Tests.Undecided}} {
		if err := refs("tests."+group.label, group.ids); err != nil {
			return nil, err
		}
		for _, id := range group.ids {
			if other := expected[id]; other != "" {
				return nil, fmt.Errorf("tests：%s 同时出现在 %s 和 %s", id, other, group.label)
			}
			expected[id] = group.label
		}
	}
	for _, id := range reviewKeys(m.Statements) {
		if expected[id] == "" {
			return nil, fmt.Errorf("tests：%s 缺少预期，请填写 in / out / undecided 之一", id)
		}
	}
	return expected, nil
}

type reviewStatement struct {
	ID, Text, Label, Expected string
	Assumed                   bool
}
type reviewChain struct {
	ID         string
	Premises   []string
	Conclusion string
	Weight     float64
}
type reviewIssue struct {
	ID, Status string
	Positions  []string
}
type reviewChange struct{ ID, From, To string }
type reviewTrial struct {
	Removed string
	Changes []reviewChange
}
type reviewResult struct {
	Schema, Engine, Semantics, Standard, Scheme, InputSHA256 string
	Title, Note                                              string
	Statements                                               map[string]reviewStatement
	Issues                                                   []reviewIssue
	Arguments                                                []reviewChain
	Trials                                                   []reviewTrial
}

func evaluateReview(data []byte) (*reviewResult, error) {
	m, err := decodeReview(data)
	if err != nil {
		return nil, err
	}
	expected, err := m.check()
	if err != nil {
		return nil, err
	}

	// Do not feed predictions into the evaluator. Canonical typed YAML also
	// keeps YAML 1.1 boolean-like IDs from disappearing in interface{} slices.
	m.Tests.In, m.Tests.Out, m.Tests.Undecided = nil, nil, nil
	canonical, err := yaml.Marshal(m)
	if err != nil {
		return nil, err
	}
	g, err := native.Import(bytes.NewReader(canonical))
	if err != nil {
		return nil, fmt.Errorf("引擎导入：%w", err)
	}
	if problems := validation.Validate(g); len(problems) > 0 {
		return nil, fmt.Errorf("引擎校验：%v", problems)
	}
	if err = g.Infer(); err != nil {
		return nil, fmt.Errorf("引擎推导：%w", err)
	}
	labels := g.GroundedLabelling()
	r := &reviewResult{
		Schema: "cn-review/1", Engine: common.Version, Semantics: "CAES grounded",
		Standard: "PE", Scheme: "linked", InputSHA256: reviewHash(data),
		Title: m.Meta.Title, Note: m.Meta.Note, Statements: map[string]reviewStatement{},
		Trials: []reviewTrial{},
	}
	assumed := caes.SliceToMap(m.Assumptions)
	var wrong []string
	for _, id := range reviewKeys(m.Statements) {
		s := g.Statements[id]
		if s == nil || s.Text != m.Statements[id] {
			return nil, fmt.Errorf("statements.%s：导入结果与输入不一致", id)
		}
		got := labels[s].String()
		if got != expected[id] {
			wrong = append(wrong, fmt.Sprintf("%s 预期 %s，实际 %s", id, expected[id], got))
		}
		r.Statements[id] = reviewStatement{id, s.Text, got, expected[id], assumed[id]}
	}
	if len(wrong) > 0 {
		return nil, fmt.Errorf("tests 不符：%s", strings.Join(wrong, "；"))
	}

	for _, id := range reviewKeys(m.Arguments) {
		a := m.Arguments[id]
		arg := g.Arguments[id]
		if arg == nil || len(a.Premises) != len(arg.Premises) || arg.Conclusion.Id != a.Conclusion {
			return nil, fmt.Errorf("arguments.%s：导入不一致", id)
		}
		for i, p := range a.Premises {
			if arg.Premises[i].Stmt.Id != p {
				return nil, fmt.Errorf("arguments.%s.premises[%d]：导入不一致", id, i)
			}
		}
		r.Arguments = append(r.Arguments, reviewChain{id, a.Premises, a.Conclusion, arg.GetWeight(labels)})
	}
	for _, id := range reviewKeys(m.Issues) {
		x := m.Issues[id]
		status := "没有立场获得有效支持"
		for _, p := range x.Positions {
			s := g.Statements[p]
			if labels[s] == caes.In {
				status = "接受 " + p
				if assumed[p] {
					status += "（直接假设）"
				}
				break
			}
			if labels[s] == caes.Undecided {
				status = "存在未决立场"
				break
			}
			if s.Supported(labels) {
				status = "支持权重并列，均未被接受"
			}
		}
		r.Issues = append(r.Issues, reviewIssue{id, status, x.Positions})
	}
	// GroundedLabelling re-initializes the assumption set on every call.
	// Remove exactly one original assumption, not one more at each step.
	for i, id := range m.Assumptions {
		g.Assumptions = append(append([]string{}, m.Assumptions[:i]...), m.Assumptions[i+1:]...)
		next := g.GroundedLabelling()
		trial := reviewTrial{Removed: id, Changes: []reviewChange{}}
		for _, key := range reviewKeys(m.Statements) {
			s := g.Statements[key]
			if labels[s] != next[s] {
				trial.Changes = append(trial.Changes, reviewChange{key, labels[s].String(), next[s].String()})
			}
		}
		r.Trials = append(r.Trials, trial)
	}
	return r, nil
}

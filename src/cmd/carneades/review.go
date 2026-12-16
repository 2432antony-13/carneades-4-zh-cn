// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package main

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"flag"
	"fmt"
	"html/template"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const helpReview = `
carneades review -out <新目录> <教学.yml>
carneades review -verify <已有目录>

中文教学 YAML 子集：显式 PE 争点、linked 论证，tests 覆盖全部陈述。
验证每条预期，逐个撤去假设重算，并保存输入原文、论证图及可复算结果。
输出只写入全新目录。失败返回非零，已有目录永不覆盖。
请勿输入敏感材料。仅检查形式模型，不核验事实或作法律判断。
详见 docs/zh-CN/论证复核.md。
`

//go:embed review.html
var reviewPage string

type reviewFile struct {
	name string
	data []byte
}

func reviewHash(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

func reviewFiles(data []byte) ([]reviewFile, error) {
	r, err := evaluateReview(data)
	if err != nil {
		return nil, err
	}
	result, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, err
	}
	page, err := template.New("graph").Parse(strings.ReplaceAll(reviewPage, "\r\n", "\n"))
	if err != nil {
		return nil, err
	}
	var html bytes.Buffer
	if err = page.Execute(&html, r); err != nil {
		return nil, err
	}
	files := []reviewFile{{"input.yml", data}, {"result.json", append(result, '\n')}, {"index.html", html.Bytes()}}
	var sums bytes.Buffer
	for _, f := range files {
		fmt.Fprintf(&sums, "%s  %s\n", reviewHash(f.data), f.name)
	}
	return append(files, reviewFile{"SHA256SUMS", sums.Bytes()}), nil
}

func readReviewFile(path string, max int) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s：需要非符号链接的普通文件", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > max {
		return nil, fmt.Errorf("%s：超过 %d 字节限制", path, max)
	}
	return data, nil
}

// No in-place replacement. Claim an unused directory and write the manifest
// last. Leave interrupted writes visibly incomplete instead of deleting paths
// that may have been concurrently populated by another program.
func publishReview(dir string, files []reviewFile) error {
	// A nested output would make a previously complete four-file pack invalid.
	parent := filepath.Dir(filepath.Clean(dir))
	if _, err := os.Lstat(filepath.Join(parent, "SHA256SUMS")); err == nil {
		if _, err := os.Lstat(filepath.Join(parent, "input.yml")); err == nil {
			return fmt.Errorf("请在旧复核目录之外另建结果")
		}
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return fmt.Errorf("需要全新目录，未覆盖已有结果：%w", err)
	}
	for _, item := range files {
		f, err := os.OpenFile(filepath.Join(dir, item.name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, err = f.Write(item.data)
		if err == nil {
			err = f.Sync()
		}
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
	}
	return compareReview(dir, files)
}

func compareReview(dir string, files []reviewFile) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(entries) != len(files) {
		return fmt.Errorf("复核目录有缺件或多余文件，需要 %d 个文件", len(files))
	}
	for _, f := range files {
		data, err := readReviewFile(filepath.Join(dir, f.name), len(f.data))
		if err != nil {
			return err
		}
		if !bytes.Equal(data, f.data) {
			return fmt.Errorf("%s 与重算结果不一致", f.name)
		}
	}
	return nil
}

func runReview(args []string) error {
	cmd := flag.NewFlagSet("review", flag.ContinueOnError)
	out := cmd.String("out", "", "全新复核目录")
	verify := cmd.String("verify", "", "重算并核对已有目录")
	cmd.Usage = func() { fmt.Fprint(cmd.Output(), helpReview) }
	if err := cmd.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}
	var source string
	switch {
	case *verify != "" && *out == "" && cmd.NArg() == 0:
		info, err := os.Lstat(*verify)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("需要已有复核目录，不能是链接")
		}
		source = filepath.Join(*verify, "input.yml")
	case *out != "" && *verify == "" && cmd.NArg() == 1:
		source = cmd.Arg(0)
	default:
		return fmt.Errorf("%s", helpReview)
	}
	data, err := readReviewFile(source, reviewLimit)
	if err != nil {
		return err
	}
	files, err := reviewFiles(data)
	if err != nil {
		return err
	}
	if *verify != "" {
		if err := compareReview(*verify, files); err != nil {
			return err
		}
		fmt.Printf("重算一致（非数字签名）｜输入 SHA-256 %s\n", reviewHash(data))
		return nil
	}
	if err := publishReview(*out, files); err != nil {
		return err
	}
	fmt.Printf("预期一致｜请打开 %s｜输入 SHA-256 %s\n", filepath.Join(*out, "index.html"), reviewHash(data))
	return nil
}

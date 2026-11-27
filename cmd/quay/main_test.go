package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunVersionOutput(t *testing.T) {
	var out, errb bytes.Buffer
	if code := runVersion(&out, &errb, nil); code != 0 || out.String() != "quay v0.1.0 schema=1\n" || errb.Len() != 0 {
		t.Fatalf("version: code=%d out=%q err=%q", code, out.String(), errb.String())
	}
}

func TestRunSampleAndValidate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ds")
	var out, errb bytes.Buffer
	code := runSample(&out, &errb, []string{"--out", dir})
	if code != 0 {
		t.Fatalf("sample code=%d err=%q", code, errb.String())
	}
	want := "created " + dir + " rows=5 source=fixture\n"
	if out.String() != want || errb.Len() != 0 {
		t.Fatalf("sample stdout=%q want=%q stderr=%q", out.String(), want, errb.String())
	}
	out.Reset()
	errb.Reset()
	code = runValidate(&out, &errb, []string{"--dataset", dir})
	if code != 0 {
		t.Fatalf("validate code=%d err=%q", code, errb.String())
	}
	if out.String() != "ok rows=5 missing=0 source=fixture\n" || errb.Len() != 0 {
		t.Fatalf("validate stdout=%q stderr=%q", out.String(), errb.String())
	}
}

func TestRunValidateErrors(t *testing.T) {
	var out, errb bytes.Buffer
	code := runValidate(&out, &errb, []string{"--dataset", filepath.Join(t.TempDir(), "nope")})
	if code != 2 || out.Len() != 0 || !strings.Contains(errb.String(), "文件不存在") {
		t.Fatalf("缺失数据集: code=%d out=%q err=%q", code, out.String(), errb.String())
	}
	// 数据错误模板：无 help 尾注。
	out.Reset()
	errb.Reset()
	dir := filepath.Join(t.TempDir(), "ds")
	runSample(&bytes.Buffer{}, &bytes.Buffer{}, []string{"--out", dir})
	code = runValidate(&out, &errb, []string{"--dataset", dir, "extra-arg"})
	if code != 2 || !strings.Contains(errb.String(), "未知的参数") {
		t.Fatalf("位置参数: code=%d err=%q", code, errb.String())
	}
}

func TestPositionalArgsRejected(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ds")
	if code := runSample(&bytes.Buffer{}, &bytes.Buffer{}, []string{"--out", dir, "extra"}); code != 2 {
		t.Fatalf("sample 位置参数应退 2, got %d", code)
	}
	if code := runValidate(&bytes.Buffer{}, &bytes.Buffer{}, []string{"--dataset", dir, "extra"}); code != 2 {
		t.Fatalf("validate 位置参数应退 2, got %d", code)
	}
	// --base-url 写在位置参数之前：位置参数之后的参数不会被解析；校验一旦被打破，请求也只会发往回环地址的 1 号端口。
	if code := runFetch(&bytes.Buffer{}, &bytes.Buffer{}, []string{"--source", "okx", "--from", "2025-01-01T00:00:00Z", "--to", "2025-01-01T01:00:00Z",
		"--out", dir, "--base-url", "https://127.0.0.1:1", "extra"}); code != 2 {
		t.Fatalf("fetch 位置参数应退 2, got %d", code)
	}
}

func TestParseTimeArgMessage(t *testing.T) {
	_, err := parseTimeArg("--from", "2025-01-01")
	if err == nil || !strings.Contains(err.Error(), `"2025-01-01"`) || strings.Contains(err.Error(), "parsing time") {
		t.Fatalf("RFC3339 错误串须含原始输入且无 Go 底层噪音: %v", err)
	}
}

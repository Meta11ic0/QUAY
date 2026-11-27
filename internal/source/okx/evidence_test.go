package okx

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"example.com/quay/internal/domain"
	"example.com/quay/internal/wire"
)

// 响应头块的上限在真实传输上生效：60 KiB 通过；70 KiB 被客户端拒收，按网络错误重试，耗尽后退出 3。
// 证据里每次尝试都有 meta，错误说明非空，没有正文；证据里的响应头最多 64 条、值不超过 512 字节。
func TestDownloadHeaderLimit(t *testing.T) {
	runBoth(t, func(t *testing.T, h2 bool) {
		rig := newRig(t, h2, series(m(0), 3), smallLimits())
		rig.ex.Script[1] = script{Header: map[string]string{"X-Big": strings.Repeat("a", 60<<10)}, Body: []byte(pageOf(series(m(0), 3)...))}
		res, fault := rig.run(t, m(0), m(3))
		if fault != nil || len(res.Bars) != 3 {
			t.Fatalf("60 KiB 的响应头应通过: %v", fault)
		}
		metas := rig.metas(t)
		for _, h := range metas[0].Headers {
			if len(h[1]) > wire.MaxHeaderValueBytes {
				t.Errorf("证据里的头值应不超过 %d 字节: %d", wire.MaxHeaderValueBytes, len(h[1]))
			}
		}
		big := newRig(t, h2, series(m(0), 3), smallLimits())
		for i := 1; i <= 4; i++ {
			big.ex.Script[i] = script{Header: map[string]string{"X-Big": strings.Repeat("a", 70<<10)}}
		}
		res, fault = big.run(t, m(0), m(3))
		f := wantFault(t, res, fault, domain.ReasonUpstreamNetwork, 3)
		metas = big.metas(t)
		if big.ex.Hits() != 4 || len(metas) != 4 || f.Location != "request 4" {
			t.Errorf("应 4 次尝试都被拒: 命中 %d、证据 %d 份、位置 %q", big.ex.Hits(), len(metas), f.Location)
		}
		for i, mt := range metas {
			if mt.Status != 0 || mt.Proto != "" || mt.Error == "" || mt.BodyBytes != 0 {
				t.Errorf("第 %d 份证据应记录「没有拿到响应头」: %+v", i+1, mt)
			}
			if _, has := big.fs.data[fmt.Sprintf("/o/ds/raw/%04d.body", i+1)]; has {
				t.Errorf("没有拿到响应头时不应有正文文件")
			}
		}
		if !strings.Contains(f.Message, "；此前已重试 3 次（等待 1 秒、2 秒、4 秒）；记录见 /o/ds/raw/0004.meta.json") {
			t.Errorf("消息不符: %s", f.Message)
		}
	})
}

// 导出黄金样例：一次「429（Retry-After: 5）后成功」的下载里两份证据的 meta 与正文，写给 RECORD 做字面依据。
// 只在设置了 QUAY_GOLDEN_DIR 时导出。
func TestExportGoldenEvidence(t *testing.T) {
	dir := os.Getenv("QUAY_GOLDEN_DIR")
	if dir == "" {
		t.Skip("没有指定 QUAY_GOLDEN_DIR")
	}
	r := newRig(t, true, series(m(0), 3), smallLimits())
	r.ex.Script[1] = script{Status: http.StatusTooManyRequests,
		Header: map[string]string{"Retry-After": "5", "Date": "Wed, 25 Nov 2026 22:00:00 GMT"},
		Body:   []byte(`{"code":"50011","msg":"Too Many Requests"}`)}
	res, fault := r.run(t, m(0), m(3))
	if fault != nil || res.Attempts != 2 {
		t.Fatalf("应 2 次尝试后成功: %v", fault)
	}
	for name, data := range r.fs.data {
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(name)), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("导出了 %d 个文件到 %s", len(r.fs.data), dir)
}

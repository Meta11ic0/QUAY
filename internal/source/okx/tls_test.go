package okx

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"example.com/quay/internal/domain"
	"example.com/quay/internal/wire"
)

// 证书校验失败走真实链路：桩让第一条连接正常握手，再让之后的新连接换成客户端不受信任的证书。
// 界定「成功握手过」的是握手本身，不是拿到响应头，也不是「之前失败过」：
//   - (d) 第一次尝试握手成功、但对端一个字节都没回，之后的证书错误照样重试；
//   - (d') 第一次尝试握手就被拒绝，同样「之前失败过一次」，之后的证书错误却不重试。
//
// 连接不复用由 rig.run 核对（新建连接数等于尝试数），桩按新连接计数的脚本才不会错位。
func TestDownloadCertErrorAfterHandshake(t *testing.T) {
	runBoth(t, func(t *testing.T, h2 bool) {
		// 两页的设置里，第 1 个请求被脚本接管，正文要自己写成第 1 页（新的在前）。
		twoPages := func(t *testing.T) (*rig, []byte) {
			t.Helper()
			lim := DefaultLimits()
			lim.PageLimit = 3
			r := newRig(t, h2, series(m(0), 6), lim)
			first := series(m(3), 3)
			return r, []byte(pageOf(first[2], first[1], first[0]))
		}
		wantSleep := func(t *testing.T, r *rig, want ...time.Duration) {
			t.Helper()
			if slept := r.clock.Slept(); fmt.Sprint(slept) != fmt.Sprint(want) {
				t.Errorf("睡眠应为 %v: %v", want, slept)
			}
		}
		wantNoHeaders := func(t *testing.T, r *rig, metas []wire.Meta, lo, hi int) {
			t.Helper()
			for i := lo; i < hi && i < len(metas); i++ {
				if mt := metas[i]; mt.Status != 0 || mt.Proto != "" || mt.Error == "" || mt.BodyBytes != 0 {
					t.Errorf("第 %d 份证据应记录「没有拿到响应头」: %+v", i+1, mt)
				}
				if _, has := r.fs.data[fmt.Sprintf("/o/ds/raw/%04d.body", i+1)]; has {
					t.Errorf("没有拿到响应头时不应有正文文件（第 %d 次）", i+1)
				}
			}
		}

		t.Run("成功一页之后证书错误、随后恢复", func(t *testing.T) {
			r, page1 := twoPages(t)
			r.ex.Script[1] = script{Body: page1, BreakCerts: 1}
			res, fault := r.run(t, m(0), m(6))
			if fault != nil {
				t.Fatalf("证书错误重试一次后应成功: %s | %s", fault.Reason, fault.Message)
			}
			if res.Attempts != 3 || res.Pages != 2 || res.Retries != 1 || len(res.Bars) != 6 {
				t.Fatalf("应 3 次尝试、2 页: %+v", res)
			}
			// 第 2 页的第 1 次尝试之前补足节流间隔；证书错误按普通网络错误退避 1 秒。
			wantSleep(t, r, 250*time.Millisecond, time.Second)
			metas := r.metas(t)
			if len(metas) != 3 || metas[1].Page != 2 || metas[1].Attempt != 1 || metas[2].Attempt != 2 || metas[2].Status != 200 {
				t.Fatalf("证据应记录第 2 页的 2 次尝试: %+v", metas)
			}
			wantNoHeaders(t, r, metas, 1, 2)
			noBadRequests(t, r)
		})

		t.Run("成功一页之后一直证书错误", func(t *testing.T) {
			r, page1 := twoPages(t)
			r.ex.Script[1] = script{Body: page1, BreakCerts: -1}
			res, fault := r.run(t, m(0), m(6))
			f := wantFault(t, res, fault, domain.ReasonUpstreamNetwork, 3)
			// 第 1 页 1 次成功；第 2 页 1 次加 3 次重试，全部证书错误。已取得的 3 根随失败带回。
			if res.Attempts != 5 || res.Pages != 1 || res.Retries != 3 || len(res.Bars) != 3 || r.ex.Hits() != 1 {
				t.Fatalf("应 5 次尝试、其中桩只被打中 1 次: %+v、命中 %d", res, r.ex.Hits())
			}
			wantSleep(t, r, 250*time.Millisecond, time.Second, 2*time.Second, 4*time.Second)
			if f.Location != "request 5" {
				t.Errorf("位置应是第 5 次尝试: %q", f.Location)
			}
			for _, want := range []string{
				"第 5 次请求（第 2 页的第 4 次尝试）的 TLS 证书校验失败（本次运行里此前已成功握手过）",
				"此前已重试 3 次（等待 1 秒、2 秒、4 秒）",
			} {
				if !strings.Contains(f.Message, want) {
					t.Errorf("消息应含 %q: %s", want, f.Message)
				}
			}
			metas := r.metas(t)
			if len(metas) != 5 || metas[1].Page != 2 || metas[4].Attempt != 4 {
				t.Fatalf("证据应记录第 2 页的 4 次尝试: %+v", metas)
			}
			wantNoHeaders(t, r, metas, 1, 5)
			noBadRequests(t, r)
		})

		t.Run("握手成功但没回字节，之后的证书错误照样重试", func(t *testing.T) {
			r := newRig(t, h2, series(m(0), 3), smallLimits())
			r.ex.Script[1] = script{Behavior: "abort", BreakCerts: 1}
			res, fault := r.run(t, m(0), m(3))
			if fault != nil {
				t.Fatalf("应 3 次尝试后成功: %s | %s", fault.Reason, fault.Message)
			}
			if res.Attempts != 3 || res.Retries != 2 || res.Pages != 1 || len(res.Bars) != 3 || r.ex.Hits() != 2 {
				t.Fatalf("应 3 次尝试、1 页，桩被打中 2 次: %+v、命中 %d", res, r.ex.Hits())
			}
			wantSleep(t, r, time.Second, 2*time.Second)
			wantNoHeaders(t, r, r.metas(t), 0, 1)
			noBadRequests(t, r)
		})

		t.Run("握手被拒之后的证书错误不重试", func(t *testing.T) {
			r := newRig(t, h2, series(m(0), 3), smallLimits())
			r.ex.RefuseNext(1)
			r.ex.BreakNext(1)
			res, fault := r.run(t, m(0), m(3))
			f := wantFault(t, res, fault, domain.ReasonUpstreamNetwork, 3)
			// 握手被拒是普通网络错误，重试一次；重试遇到证书错误，此时仍没有成功握手过，不再重试。
			if res.Attempts != 2 || res.Retries != 1 || res.Pages != 0 || r.ex.Hits() != 0 {
				t.Fatalf("应恰 2 次尝试、到不了桩: %+v、命中 %d", res, r.ex.Hits())
			}
			wantSleep(t, r, time.Second)
			wantNoHeaders(t, r, r.metas(t), 0, 2)
			// 重试经过按页记，所以这里写的是之前那一次重试；证书错误本身没有带「此前已成功握手过」，也没有再重试。
			if f.Location != "request 2" ||
				!strings.Contains(f.Message, "第 2 次请求（第 1 页的第 2 次尝试）的 TLS 证书校验失败；此前已重试 1 次（等待 1 秒），这一次不再重试；") ||
				strings.Contains(f.Message, "此前已成功握手过") {
				t.Errorf("第二次尝试的证书错误应不再重试、不带说明: 位置 %q、消息 %s", f.Location, f.Message)
			}
			noBadRequests(t, r)
		})
	})
}

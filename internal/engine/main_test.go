package engine

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"

	"example.com/quay/internal/domain"
)

// reachableEnums 是 S2 可达的全部 result、reason、status 字面值。
// 跑全量用例时，任何一项未被触达都判失败。
var reachableEnums = []string{
	"result=" + domain.ResultAccepted,
	"result=" + domain.ResultUnchanged,
	"result=" + domain.ResultIgnored,
	"result=" + domain.ResultRejected,
	// duplicate 与 outside_window 由加载器预先判定，引擎须原样放行。
	"result=" + domain.ResultDuplicate,
	"result=" + domain.ResultOutsideWindow,
	"result=" + domain.ResultGapSkipped,
	"signal_reason=" + "target_equals_pending",
	"signal_reason=" + "target_equals_position",
	"signal_reason=" + "pending_locked",
	"signal_reason=" + "target_negative",
	"signal_reason=" + "target_limit",
	"signal_reason=" + "qty_step",
	"status=" + "filled",
	"status=" + "rejected",
	"status=" + "cancelled",
	"status=" + "expired",
	"order_reason=" + "below_min_order",
	"order_reason=" + "insufficient_cash",
	"order_reason=" + "price_zero",
	"order_reason=" + "notional_zero",
	"order_reason=" + "insufficient_position",
	"order_reason=" + "negative_net_proceeds",
	"order_reason=" + "gap_cancelled",
	"order_reason=" + "session_interrupted",
	"order_reason=" + "expired_end",
}

func TestMain(m *testing.M) {
	code := m.Run()
	// 枚举覆盖只在跑全量用例时核对：用 -run 选跑子集、-skip 跳过用例或 -list 只列用例时，
	// 未选中的用例所触达的值自然缺席。
	for _, name := range []string{"test.run", "test.skip", "test.list"} {
		if f := flag.Lookup(name); f != nil && f.Value.String() != "" {
			os.Exit(code)
		}
	}
	var missing []string
	for _, e := range reachableEnums {
		if !seenEnums[e] {
			missing = append(missing, e)
		}
	}
	if len(missing) > 0 {
		fmt.Fprintln(os.Stderr, "以下 S2 可达的枚举字面值未被任何用例触达: "+strings.Join(missing, ", "))
		code = 1
	}
	os.Exit(code)
}

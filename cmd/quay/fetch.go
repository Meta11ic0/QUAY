package main

import (
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"example.com/quay/internal/clock"
	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
	"example.com/quay/internal/outdir"
	"example.com/quay/internal/source/okx"
	"example.com/quay/internal/wire"
)

// fetchInput 是 flag 契约校验之后一次 fetch（okx）所需的全部输入。
type fetchInput struct {
	out          string
	fromMS, toMS int64
	// baseRaw 是 --base-url 的原样，空串表示省略。
	baseRaw string
	limits  okx.Limits
	fs      outdir.FS
	clock   clock.Clock
	// roots 是注入的根证书池；生产为 nil，用系统根证书。
	roots *x509.CertPool
	// download 与 build 在生产为 nil，即 okx.Download 与 dataset.Build；测试注入它们来造非 Fault 的错误。
	download func(okx.Input) (*okx.Result, *domain.Fault)
	build    func(dataset.BuildInput) (dataset.BuildFiles, error)
}

// fetchError 是 fetch 失败时对外形态：三行 stderr 已在收尾时拼好。stdout 在失败时保持为空。
type fetchError struct {
	err   error
	lines []string
}

func (e *fetchError) Error() string { return strings.Join(e.lines, "\n") }
func (e *fetchError) Unwrap() error { return e.err }

// fetchRun 是一次 fetch 进行中的状态。
type fetchRun struct {
	in     fetchInput
	base   *url.URL
	source string // 空值表示 OKX REST
	// rec 是证据记录器；raw/ 建成之后才有。
	rec *wire.Recorder
	// res 是下载的结果，失败时是已取得的进度。
	progress fetchProgress
	// gap 是数据集的首尾或中间缺口，只在生成失败时非空。
	gap *dataset.GapError
	// publishing 为真表示开始发布 bars.csv 与 dataset.json；rawFailed 为真表示 raw/ 建不出来。
	publishing bool
	rawFailed  bool
}

type fetchProgress struct {
	attempts      int
	bars          int
	minOpenMS     int64
	unconfirmedAt []int64
}

// runFetchWith 执行一次 okx 的 fetch。校验与执行的顺序是冻结的：用法校验（全部在建目录之前）、
// 独占创建输出目录、建 raw/、下载（每次尝试都存证）、生成两个文件、发布（dataset.json 最后写，是唯一的成功判据）。
// 建目录之后的任何失败都走同一个收尾：删 bars.csv（如果已经开始发布）、尽力写 failure.json、拼出三行 stderr。
// 每个失败出口都返回 *domain.Fault（经 fetchError 包一层）；成功时返回 stdout 行。
func runFetchWith(in fetchInput) (string, error) {
	f := &fetchRun{in: in}
	line, err := f.run()
	if err != nil {
		return "", err
	}
	return line, nil
}

func (f *fetchRun) run() (string, error) {
	if fault := f.validate(); fault != nil {
		return "", fault
	}
	if err := f.open(); err != nil {
		return "", err
	}
	download := f.in.download
	if download == nil {
		download = okx.Download
	}
	res, fault := download(okx.Input{
		Base: f.base, FromMS: f.in.fromMS, ToMS: f.in.toMS, Limits: f.in.limits,
		Client: wire.NewClient(f.in.roots, f.in.limits.RequestTimeout), Clock: f.in.clock, Evidence: f.rec, OutDir: f.in.out,
	})
	// 收尾要读进度，所以下载没有给出结果（成功或失败）时先补成空值。
	if res == nil {
		res = &okx.Result{}
	}
	f.progress = fetchProgress{attempts: res.Attempts, bars: len(res.Bars), minOpenMS: res.MinOpenMS,
		unconfirmedAt: res.Stats.UnconfirmedAt}
	if fault != nil {
		return "", f.fail(fault)
	}
	if fault == nil && len(res.Bars) == 0 && res.Attempts == 0 {
		return "", f.fail(domain.NewFault(domain.FaultInternal, domain.ReasonEngineInvariant, "", "下载没有返回结果"))
	}
	build := f.in.build
	if build == nil {
		build = dataset.Build
	}
	files, err := build(dataset.BuildInput{
		Source: dataset.SourceOKXRest, Market: okx.Market, Instrument: okx.Instrument, BaseUnit: okx.BaseUnit, QuoteUnit: okx.QuoteUnit,
		FromMS: f.in.fromMS, ToMS: f.in.toMS, Bars: res.Bars,
		DuplicatesIgnored: res.Stats.DuplicatesIgnored, UnconfirmedSkipped: res.Stats.UnconfirmedSkipped, UnconfirmedAt: res.Stats.UnconfirmedAt,
	})
	if err != nil {
		var gap *dataset.GapError
		if errors.As(err, &gap) {
			f.gap = gap
			return "", f.fail(f.gapFault(gap))
		}
		return "", f.fail(err)
	}
	if err := f.publish(files); err != nil {
		return "", err
	}
	return fmt.Sprintf("fetched out=%s source=%s market=%s instrument=%s from=%s to=%s bars=%d requests=%d retries=%d duplicates_ignored=%d unconfirmed_skipped=%d",
		f.in.out, dataset.SourceOKXRest, okx.Market, okx.Instrument, utcSecond(f.in.fromMS), utcSecond(f.in.toMS), len(res.Bars),
		res.Attempts, res.Retries, res.Stats.DuplicatesIgnored, res.Stats.UnconfirmedSkipped), nil
}

func (f *fetchRun) open() error {
	if err := outdir.CreateDir(f.in.fs, f.in.out); err != nil {
		return err
	}
	rawDir := filepath.Join(f.in.out, "raw")
	if err := f.in.fs.Mkdir(rawDir); err != nil {
		f.rawFailed = true
		return f.fail(f.localFault("raw", "创建目录 %s 失败: %s", rawDir, errText(err)))
	}
	f.rec = wire.NewRecorder(f.in.fs, f.in.out, f.in.clock)
	return nil
}

func (f *fetchRun) publish(files dataset.BuildFiles) error {
	f.publishing = true
	if err := outdir.Publish(f.in.fs, f.in.out,
		[]outdir.File{{Name: "bars.csv", Data: files.BarsCSV}},
		outdir.File{Name: "dataset.json", Data: files.DatasetJSON}); err != nil {
		return f.fail(f.writeFault(err))
	}
	return nil
}

// validate 做用法校验：起点不早于 1970、范围不超过上限、结束不晚于本机当前时刻（等于允许）、基址合法。
// 全部发生在建目录之前。用法类的原因码不进 failure.json，所以不必在封闭清单内。
func (f *fetchRun) validate() *domain.Fault {
	in := &f.in
	if in.fromMS < 0 {
		return usagef("from_before_epoch", "--from %s 早于 1970-01-01T00:00:00Z；时刻不得早于该下限", utcSecond(in.fromMS))
	}
	if !in.limits.WindowOK(in.fromMS, in.toMS) {
		return usagef("range_too_long", "时间范围 %s 至 %s 共 %s，超过单次下载上限 %s；请把 --from 改到不早于 %s",
			utcSecond(in.fromMS), utcSecond(in.toMS), span(in.toMS-in.fromMS), span(in.limits.MaxRange.Milliseconds()),
			utcSecond(in.toMS-in.limits.MaxRange.Milliseconds()))
	}
	if now := in.clock.Now(); in.toMS > now.UnixMilli() {
		return usagef("to_in_future", "--to %s 晚于本机当前时刻 %s（UTC）；只能拉取已结束的区间，请把 --to 改到 %s 或更早",
			utcSecond(in.toMS), now.UTC().Format(time.RFC3339), utcSecond(now.UnixMilli()/60000*60000))
	}
	raw := in.baseRaw
	if raw == "" {
		raw = okx.DefaultBaseURL
	}
	base, fault := okx.ParseBaseURL(raw)
	if fault != nil {
		return fault
	}
	f.base = base
	return nil
}

// fail 是建目录之后唯一的收尾：删 bars.csv（如果已经开始发布）、尽力写 failure.json、拼出三行 stderr。
// 退出码由原错误决定；收尾时出的问题只写进 stderr，不改退出码。
// 非 Fault 的错误、内部不变量、原因码不在封闭清单里的 Fault 都按内部错误处理（E7）：退 4、不写 failure.json、第 1 行带上主因。
func (f *fetchRun) fail(err error) error {
	err = internalized(err)
	window := "（VoyageFeed）: "
	if f.source != dataset.SourceVoyageREST || f.in.fromMS < f.in.toMS {
		window = "（区间 " + utcSecond(f.in.fromMS) + " 至 " + utcSecond(f.in.toMS) + "）: "
	}
	localPrefix := "本地写入失败" + window
	internalPrefix := "内部错误" + window

	// 先把错误规范成一个 Fault，消息就是 stderr 的第 1 行（去掉前缀）：stderr 与 failure.json 出自同一个值，逐字相同。
	// 上游类与数据类由适配器写好；本地类在这里补上类别与区间；非 Fault 的错误与内部不变量没有 failure.json 可查，
	// 所以换成带区间的内部错误（E7）。
	var fault *domain.Fault
	switch {
	case !errors.As(err, &fault):
		err = domain.NewFault(domain.FaultInternal, domain.ReasonEngineInvariant, "", "%s%s", internalPrefix,
			domain.CleanText(errText(err), domain.MaxMessageBytes))
	case fault.Kind == domain.FaultInternal && !strings.HasPrefix(fault.Message, internalPrefix):
		err = domain.NewFault(domain.FaultInternal, fault.Reason, fault.Location, "%s%s", internalPrefix, f.singleLine(fault.Message))
	case fault.Kind == domain.FaultIO && !strings.HasPrefix(fault.Message, localPrefix):
		err = domain.NewFault(domain.FaultIO, fault.Reason, fault.Location, "%s%s", localPrefix, f.singleLine(fault.Message))
	}
	// err 可能是包着 Fault 的别的错误值（fmt.Errorf 的 %w）：errors.As 找到的那个 Fault 才是事实来源，
	// 之后一律用它，返回给调用方的错误值也是它。没有检查的类型断言在这里会 panic。
	if e, ok := err.(*domain.Fault); ok {
		fault = e
	} else {
		err = fault
	}
	// 出口兜底：整条消息不超过 1024 字节；真的截断了才换新对象，不改写别人的错误值。
	if clipped := domain.ClipText(fault.Message, domain.MaxMessageBytes); clipped != fault.Message {
		fault = domain.NewFault(fault.Kind, fault.Reason, fault.Location, "%s", clipped)
		err = fault
	}
	line1 := fault.Message
	// 存证失败：位置是 raw/ 下的文件，raw/ 里只有已经写完的证据。
	evidenceFailed := fault.Kind == domain.FaultIO && strings.HasPrefix(fault.Location, "raw"+string(filepath.Separator))

	// 发布阶段失败：bars.csv 可能已经写出。没有成功清单的目录不该留着看似可用的数据。
	var notes []string
	if f.publishing {
		switch rmErr := f.in.fs.Remove(filepath.Join(f.in.out, "bars.csv")); {
		case rmErr == nil:
			notes = append(notes, "已删除 bars.csv")
		case errors.Is(rmErr, fs.ErrNotExist):
		default:
			notes = append(notes, "删除 bars.csv 失败: "+errText(rmErr)+"，该目录没有可用的数据集")
		}
	}

	// failure.json：只有 Fault 且原因码在封闭清单内才写；写不出时如实说明。
	written, unwritten := false, false
	if fault.Kind != domain.FaultInternal && domain.IsFailureReason(fault.Reason) {
		source := f.source
		if source == "" {
			source = dataset.SourceOKXRest
		}
		raw, jerr := domain.FailureJSON(fault, "fetch", source, domain.ExitCodeOf(err))
		if jerr == nil {
			jerr = f.in.fs.WriteFile(filepath.Join(f.in.out, "failure.json"), raw)
		}
		if jerr != nil {
			notes = append(notes, "failure.json 未能写出: "+errText(jerr))
			unwritten = true
		} else {
			written = true
		}
	}
	joined := func() string {
		if len(notes) == 0 {
			return ""
		}
		return "；" + strings.Join(notes, "；")
	}

	// 第 2 行：目录里留下了什么。以标准句为底的一条拼装规则（C10、C12）。
	var line2 string
	switch {
	case f.rawFailed:
		line2 = "已保留空的输出目录 " + f.in.out
		if written {
			line2 = "已保留输出目录 " + f.in.out + "（只有 failure.json；尚未发出请求）"
		}
	case evidenceFailed:
		// 存证中断：raw/ 里只有已经写完的证据，不能说「原始证据已保留」。
		stats := fmt.Sprintf("已发出 %d 次请求，已取得 %d 根；raw/ 的证据不完整，共 %d 字节", f.progress.attempts, f.progress.bars, f.rec.Bytes())
		line2 = "已保留输出目录 " + f.in.out + "（" + stats + "）"
		if written {
			line2 = "已保留输出目录 " + f.in.out + "（" + stats + "；failure.json 已写出）"
		}
	case fault.Kind == domain.FaultInternal && f.progress.attempts == 0:
		line2 = "已保留输出目录 " + f.in.out + "（尚未发出请求，raw/ 为空），未写 failure.json"
	default:
		stats := fmt.Sprintf("raw/ 共 %d 次请求、%d 字节，已取得 %d 根", f.progress.attempts, f.rec.Bytes(), f.progress.bars)
		switch {
		case written:
			line2 = "原始证据与失败详情已保留在 " + f.in.out + "（" + stats + "）"
		case fault.Kind == domain.FaultInternal:
			line2 = "原始证据已保留在 " + f.in.out + "（" + stats + "），未写 failure.json"
		default:
			line2 = "原始证据已保留在 " + f.in.out + "（" + stats + "）"
		}
	}
	line2 += joined()

	line3 := f.nextLine(err)
	if unwritten && !f.rawFailed && fault.Reason != domain.ReasonOutWrite {
		// 主因不是磁盘，而 failure.json 又没写出来：提醒还有磁盘或权限的问题。
		line3 += "；另请检查磁盘空间与目录权限"
	}
	e := &fetchError{err: err}
	e.lines = []string{"quay fetch: " + line1, line2, line3}
	return e
}

// singleLine 让一条已经有的消息可以放在第 1 行：换行换成「；」，外来片段净化，整条不超过 1024 字节。
// 内部类与本地类的消息都是 quay 自己写的，目前不会带换行；这是出口的兜底。
func (f *fetchRun) singleLine(message string) string {
	return domain.CleanText(strings.ReplaceAll(message, "\n", "；"), domain.MaxMessageBytes)
}

// internalized 把原因码不在封闭清单里的 Fault 换成内部错误：它写不进 failure.json，
// 按内部错误的三行处理、退 4，第 1 行带上主因。
func internalized(err error) error {
	var fault *domain.Fault
	if errors.As(err, &fault) && fault.Kind != domain.FaultInternal &&
		(fault.Kind == domain.FaultUsage || !domain.IsFailureReason(fault.Reason)) {
		return domain.NewFault(domain.FaultInternal, domain.ReasonEngineInvariant, "", "原因码 %s 不在封闭清单内: %s",
			domain.CleanText(fault.Reason, domain.MaxFragmentBytes), domain.ClipText(fault.Message, domain.MaxFragmentBytes))
	}
	return err
}

// nextLine 是 stderr 的第 3 行：换新目录，加上该类失败的补救。措辞统一用「换新目录重试」。
// 选哪一句只看消息里由 quay 自己写的那一段（explained），不看排在最后的上游片段，免得外来文本把补救句带偏。
func (f *fetchRun) nextLine(err error) string {
	if f.gap != nil {
		return f.gapAdvice()
	}
	var fault *domain.Fault
	if !errors.As(err, &fault) {
		return "这是 quay 的缺陷，请连同 raw/ 目录反馈"
	}
	if f.source == dataset.SourceVoyageREST {
		switch fault.Reason {
		case domain.ReasonDataWindow:
			return "请按原始状态响应中的模拟时间缩短区间，或等模拟市场继续运行后换新目录重试"
		case domain.ReasonDataGap:
			return "请按模拟市场的交易时段调整区间，或等行情确认后换新目录重试"
		}
	}
	ex := explained(fault.Message)
	switch fault.Reason {
	case domain.ReasonUpstreamNetwork:
		if strings.Contains(ex, "连接代理失败") {
			return "请检查代理环境变量（HTTPS_PROXY、https_proxy）指向的代理是否在运行，修正后换新目录重试"
		}
		if strings.Contains(ex, "证书校验失败") {
			// 还没成功握手过：多半是 --base-url 写错、系统根证书缺或系统时钟不对。此前握手成功过：多半是个别节点或证书轮换的
			// 瞬时问题，与 --base-url 无关，重试已用完，所以先让用户稍后再试。
			if strings.Contains(ex, "此前已成功握手过") {
				return "请稍后换新目录重试；持续出现可检查系统时钟与系统根证书，或连同 raw/ 目录反馈"
			}
			return "请核对 --base-url、系统根证书与系统时钟，修正后换新目录重试；若本地没有问题，稍后换新目录重试"
		}
		return "请检查网络、代理环境变量或 --base-url，可达后换新目录重试"
	case domain.ReasonUpstreamTimeout:
		return "请检查网络、代理环境变量或 --base-url，可达后换新目录重试"
	case domain.ReasonUpstreamRateLimited:
		if asked, ok := okx.AskedRetryAfter(&domain.Fault{Message: ex}); ok {
			return fmt.Sprintf("请至少等待 %d 秒，再换新目录重试", int(asked/time.Second))
		}
		return "请等待一分钟以上，再换新目录重试"
	case domain.ReasonUpstreamBusiness:
		return "请换新目录重试；持续出现可连同 raw/ 目录反馈，并核对 --base-url 指向 OKX 通用生产端点"
	case domain.ReasonUpstreamHTTP:
		if strings.Contains(ex, "重定向") {
			if strings.Contains(fault.Message, "；Location: ") {
				return "请把 --base-url 改为该 Location 的协议与主机后换新目录重试"
			}
			return "请核对 --base-url：上游返回了重定向，quay 不跟随重定向"
		}
		// 过长的 Retry-After（429 与 5xx）与限流用同一句。
		if asked, ok := okx.AskedRetryAfter(&domain.Fault{Message: ex}); ok {
			return fmt.Sprintf("请至少等待 %d 秒，再换新目录重试", int(asked/time.Second))
		}
		if status, ok := httpStatus(&domain.Fault{Message: ex}); ok && status >= 500 {
			return "请稍后换新目录重试"
		}
		return "请核对 --base-url，并对照 raw/ 里的响应确认原因"
	case domain.ReasonUpstreamBadResponse:
		return "请核对 --base-url，并检查是否有改写响应的代理；之后换新目录重试，仍出现可连同 raw/ 目录反馈"
	case domain.ReasonUpstreamBodyTruncated, domain.ReasonUpstreamPageStalled, domain.ReasonUpstreamRowsOverLimit, domain.ReasonUpstreamBodyTooLarge:
		return "请换新目录重试；仍出现可连同 raw/ 目录反馈"
	case domain.ReasonUpstreamEmptyPage:
		if f.progress.minOpenMS == 0 {
			return "OKX 的 1 分钟历史有保留期限，可能不保留这么早的数据；请核对 --from 与 --to，或改用更近的区间后换新目录重试"
		}
		return "OKX 的 1 分钟历史可能不保留这么早的数据；请把 --from 改到不早于 " + utcSecond(f.progress.minOpenMS) + " 后换新目录重试"
	case domain.ReasonUpstreamBudgetExceeded:
		// 按次数触发、而最后一次是限流时，提醒重试前多等一会儿。
		wait := ""
		if strings.Contains(ex, "的结果是上游限流") {
			wait = "；上游正在限流，重试前请等待一分钟以上"
		}
		if f.progress.minOpenMS == 0 {
			return "请缩短时间范围后换新目录重试" + wait
		}
		return "请缩短时间范围，或以 " + utcSecond(f.progress.minOpenMS) + " 为界拆成两段，换新目录重试" + wait
	case domain.ReasonDataBadRow, domain.ReasonDataConflict:
		return "请对照原文：字段本身异常是上游问题，字段正常却报错是 quay 的解析缺陷；可换新目录重试一次，仍出现请连同 raw/ 目录反馈"
	case domain.ReasonOutWrite:
		return "请检查磁盘空间与目录权限，修正后换新目录重试"
	}
	return "这是 quay 的缺陷，请连同 raw/ 目录反馈"
}

// explained 是消息里由 quay 自己写的那一段：类别、位置、出了什么错、重试说明与证据指向，不含排在最后的上游片段。
func explained(message string) string {
	// 取四个标记里最靠前的位置：对手方的文本里可能伪造后面的标记。
	cut := len(message)
	for _, mark := range []string{"；原文见 ", "；记录见 ", "；已收到的部分见 ", "；全部响应见 "} {
		if i := strings.Index(message, mark); i >= 0 && i < cut {
			cut = i
		}
	}
	return message[:cut]
}

// gapAdvice 是数据缺分钟时第 3 行：缺首段就给可用的 --from，缺尾段就给可用的 --to，都在时两个都给；
// 只缺中段时建议重试一次并说明可以按缺口拆开分别下载。首段或整个区间里有上游尚未确认的 K 线时，先建议等它确认。
func (f *fetchRun) gapAdvice() string {
	g := f.gap
	if g.LastCloseMS == 0 {
		if len(f.progress.unconfirmedAt) > 0 {
			return "区间内的 K 线都还没有被上游确认：请等几分钟后再试（换新目录）"
		}
		return "请核对 --from 与 --to，或改用更近的区间后换新目录重试"
	}
	head := g.Gaps[0].StartMS == g.FromMS
	tail := g.Gaps[len(g.Gaps)-1].EndMS == g.ToMS
	// 落在缺口里的未确认 K 线：等上游确认后就有了。
	unconfirmed := 0
	for _, ms := range f.progress.unconfirmedAt {
		for _, gap := range g.Gaps {
			if gap.Contains(ms) {
				unconfirmed++
				break
			}
		}
	}
	var steps []string
	if head {
		steps = append(steps, "把 --from 改到不早于 "+utcSecond(g.FirstOpenMS))
	}
	if tail {
		steps = append(steps, "把 --to 改到不晚于 "+utcSecond(g.LastCloseMS))
	}
	switch {
	case len(steps) == 2:
		return "请" + strings.Join(steps, "、") + "，或等几分钟后再试（换新目录）"
	case len(steps) == 1 && head && unconfirmed > 0:
		return "请等上游确认后换新目录重试，或" + steps[0] + " 后换新目录重试"
	case len(steps) == 1 && head:
		return "请" + steps[0] + " 后换新目录重试"
	case len(steps) == 1:
		return "请" + steps[0] + "，或等几分钟后再试（换新目录）"
	case len(g.Gaps) == 1:
		gap := g.Gaps[0]
		return "请换新目录重试一次；仍缺说明上游该分钟确无数据，可把区间拆到缺口两侧分别下载（" + utcSecond(gap.StartMS) +
			" 之前与 " + utcSecond(gap.EndMS) + " 之后各下载一次）"
	}
	var starts []string
	for i, gap := range g.Gaps {
		if i == 5 {
			starts = append(starts, fmt.Sprintf("另有 %d 段", len(g.Gaps)-5))
			break
		}
		starts = append(starts, utcSecond(gap.StartMS))
	}
	return "请换新目录重试一次；仍缺说明上游这些分钟确无数据，可把区间按缺口拆成几段分别下载（缺口起点 " + strings.Join(starts, "、") + "）"
}

// localFault 生成一个本地写入失败：类别、区间、位置（相对输出目录的路径）与出了什么错。
func (f *fetchRun) localFault(location, format string, a ...any) error {
	return domain.NewFault(domain.FaultIO, domain.ReasonOutWrite, location, "本地写入失败（区间 %s 至 %s）: "+format,
		append([]any{utcSecond(f.in.fromMS), utcSecond(f.in.toMS)}, a...)...)
}

// writeFault 把 outdir 给出的写入失败改成带类别与区间的本地写入失败，位置统一成相对输出目录的路径。
// 说明写成「写入 <路径> 失败: <最内层的系统错误>」，与存证失败同一写法，不带系统错误里重复的「write <路径>: 」前缀。
func (f *fetchRun) writeFault(err error) error {
	var fault *domain.Fault
	if !errors.As(err, &fault) {
		return err
	}
	location := f.relative(fault.Location)
	message := fault.Message
	// outdir 的说明是「写入 <名字> 失败: write <完整路径>: <原因>」，这里认出这一形状，换成带完整路径、不带重复前缀的写法；认不出就原样保留。
	if inner, ok := strings.CutPrefix(message, "写入 "+filepath.Base(fault.Location)+" 失败: "); ok {
		// 真实写入器先写临时文件再改名，系统错误是「open <路径>.tmp: <原因>」（权限、只读文件系统、inode 用尽）、
		// 「write <路径>.tmp: <原因>」（数据块用尽）或「rename <路径>.tmp <路径>: <原因>」；这里认出这几种形状，只留最内层的原因。
		for _, prefix := range []string{"write " + fault.Location + ": ", "open " + fault.Location + ".tmp: ",
			"write " + fault.Location + ".tmp: ", "rename " + fault.Location + ".tmp " + fault.Location + ": "} {
			inner = strings.TrimPrefix(inner, prefix)
		}
		message = "写入 " + fault.Location + " 失败: " + domain.CleanText(inner, domain.MaxFragmentBytes)
	}
	return f.localFault(location, "%s", message)
}

// relative 把输出目录下的路径写成相对输出目录的形式；不在输出目录下时只留文件名。--out 里带着 ./ 或 .. 时也算在目录下。
func (f *fetchRun) relative(name string) string {
	if rel, err := filepath.Rel(f.in.out, name); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return rel
	}
	return filepath.Base(name)
}

// gapFault 把数据集的缺口包成数据契约错误：位置是首个缺口槽位的开盘毫秒，证据指向整个 raw/ 目录。
func (f *fetchRun) gapFault(g *dataset.GapError) error {
	fault := g.Fault()
	// 缺口的消息自带「区间 … 至 …」，这里类别后面已经写了区间，去掉重复的那一段。
	detail := strings.TrimPrefix(fault.Message, fmt.Sprintf("区间 %s 至 %s ", utcSecond(f.in.fromMS), utcSecond(f.in.toMS)))
	return domain.NewFault(domain.FaultInput, domain.ReasonDataGap, fault.Location,
		"上游数据缺分钟（区间 %s 至 %s）: %s；不重试；全部响应见 %s/raw/",
		utcSecond(f.in.fromMS), utcSecond(f.in.toMS), detail, f.in.out)
}

var httpStatusRe = regexp.MustCompile(`上游返回(?:重定向)? HTTP (\d{3})`)

// httpStatus 从按状态归类的消息里取状态码。
func httpStatus(fault *domain.Fault) (int, bool) {
	m := httpStatusRe.FindStringSubmatch(fault.Message)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	return n, err == nil
}

// fetchFailure 按错误类别把失败写到 stderr。用法错误带 help 尾注；建目录之前的目录类错误沿用 backtest 的写法；
// 建目录之后的失败是收尾时拼好的三行。
func fetchFailure(w io.Writer, err error) {
	if domain.IsUsage(err) {
		fmt.Fprintf(w, "quay fetch: %s\n运行 'quay fetch --help' 查看用法。\n", err)
		return
	}
	var fe *fetchError
	if errors.As(err, &fe) {
		fmt.Fprintln(w, fe.Error())
		return
	}
	fmt.Fprintf(w, "quay fetch: %s\n", err)
}

func usagef(reason, format string, a ...any) *domain.Fault {
	return domain.NewFault(domain.FaultUsage, reason, "", format, a...)
}

func utcSecond(ms int64) string { return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05Z") }

// span 把分钟数写成「N 天 M 小时 K 分钟」里最短的一种：为零的那一段不写，整数秒以下不出现（区间对齐分钟）。
func span(ms int64) string {
	minutes := ms / 60000
	days, hours := minutes/1440, minutes%1440/60
	minutes %= 60
	var parts []string
	if days > 0 {
		parts = append(parts, fmt.Sprintf("%d 天", days))
	}
	if hours > 0 {
		parts = append(parts, fmt.Sprintf("%d 小时", hours))
	}
	if minutes > 0 || len(parts) == 0 {
		parts = append(parts, fmt.Sprintf("%d 分钟", minutes))
	}
	return strings.Join(parts, " ")
}

// errText 取系统错误里最里层的说明并净化，去掉 url.Error 那层带 URL 的前缀。
func errText(err error) string { return domain.CleanText(wire.ErrText(err), domain.MaxFragmentBytes) }

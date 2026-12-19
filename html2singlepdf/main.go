// html2singlepdf —— 把 HTML 转成一页 PDF（页高随内容自适应，不分页）
//
// 原理：调用本机的 Chrome / Edge（无头模式），以「打印」媒体加载 HTML，
// 按页面可用宽度完成排版后测量文档实际高度；再把纸张高度设为
// 「内容高度 + 上下边距」，一次性打印成单页 PDF。输出为矢量 PDF，
// 文字可选中、可搜索。上下边距默认各 10mm，页宽默认 A4 宽（210mm）。
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

const version = "1.0.0"

const usageText = `html2singlepdf —— 把 HTML 转成一页 PDF（高度自适应，不分页）

用法：
  html2singlepdf.exe [选项] <输入.html> [更多输入.html...]

选项：
  -o, --out <文件>          输出 PDF 路径（默认：输入同目录的「文件名_single.pdf」）
  -w, --width <pt>          页面宽度，单位 pt（1pt = 1/72 英寸）；默认 595.3（A4 宽 210mm）
  --margin-top <pt>         上边距，默认 10mm（约 28.3pt）
  --margin-bottom <pt>      下边距，默认 10mm（约 28.3pt）
  --margin <pt>             同时设置上、下、左、右四个边距（写在前后都可，后面的单项设置优先）
  --margin-left <pt>        左边距，默认 0
  --margin-right <pt>       右边距，默认 0
  --scale <倍率>            整体缩放倍率，默认 1（范围 0.1 ~ 2）
  --wait <毫秒>             页面加载完成后再等待的时间，默认 0（用于等异步内容渲染）
  --timeout <秒>            单个页面的加载与打印超时，默认 120
  --no-background           不打印网页背景色与背景图（默认打印）
  --chrome <路径>           指定 Chrome / Edge 可执行文件（默认自动查找）
  -v, --version             显示版本
  -h, --help                显示帮助

示例：
  html2singlepdf.exe 简历.html
  html2singlepdf.exe -o D:\out\resume.pdf --margin-top 40 --margin-bottom 40 简历.html
  html2singlepdf.exe -w 800 --scale 0.9 报告.html
  把一个或多个 HTML 文件直接拖到 html2singlepdf.exe 图标上，结果保存在 HTML 同目录。

说明：
  - 输出始终只有一页：页高 = 内容实际高度 + 上下边距，自动计算，不分页。
  - 排版使用「打印」媒体（@media print）；纸张尺寸与边距以本工具参数为准，
    网页里的 @page 尺寸/边距不生效。网页左右自带的内边距会被保留。
  - 页宽包含左右边距：内容可用宽度 = --width − 左边距 − 右边距。
  - 超过一页时自动加大页高重试；仍无法合并为一页（如页面含强制分页样式）则报错。
`

// ---------------------------------------------------------------------------
// 常量
// ---------------------------------------------------------------------------

const (
	ptPerInch = 72.0
	pxPerPt   = 96.0 / 72.0 // 1pt 对应的 CSS 像素（1 CSS px = 1/96 英寸）

	defaultWidthPt        = 210.0 / 25.4 * 72.0 // A4 宽 210mm ≈ 595.28pt
	defaultMarginTopPt    = 10.0 / 25.4 * 72.0  // 10mm ≈ 28.35pt
	defaultMarginBottomPt = 10.0 / 25.4 * 72.0  // 10mm ≈ 28.35pt

	// 测量用视口高度（CSS px）。取小值，避免 100vh 或最小视口把文档高度撑大。
	measureViewportH = 100

	// 纸张高度安全余量（pt）：抵消浏览器内部像素取整，避免最后一行被挤到第 2 页。
	pageHeightSlackPt = 1.0

	// PDF 规范建议的单页高度上限（200 英寸 = 14400pt）。
	maxPageHeightPt = 14400.0
)

// ---------------------------------------------------------------------------
// 参数解析
// ---------------------------------------------------------------------------

type options struct {
	outPath      string
	widthPt      float64
	marginTop    float64
	marginBottom float64
	marginLeft   float64
	marginRight  float64
	scale        float64
	waitMs       int
	timeoutSec   float64
	chromePath   string
	background   bool
}

func defaultOptions() options {
	return options{
		widthPt:      defaultWidthPt,
		marginTop:    defaultMarginTopPt,
		marginBottom: defaultMarginBottomPt,
		marginLeft:   0,
		marginRight:  0,
		scale:        1.0,
		waitMs:       0,
		timeoutSec:   120,
		background:   true,
	}
}

func parseArgs(args []string) (opt options, inputs []string, help bool, ver bool, err error) {
	opt = defaultOptions()
	endFlags := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if endFlags || a == "-" || !strings.HasPrefix(a, "-") {
			inputs = append(inputs, a)
			continue
		}
		if a == "--" {
			endFlags = true
			continue
		}
		name := a
		inline := ""
		hasInline := false
		if idx := strings.Index(a, "="); idx > 0 {
			name = a[:idx]
			inline = a[idx+1:]
			hasInline = true
		}
		val := func() (string, error) {
			if hasInline {
				return inline, nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("选项 %s 缺少参数值", name)
			}
			i++
			return args[i], nil
		}
		parseFloat := func(purpose string) (float64, error) {
			v, e := val()
			if e != nil {
				return 0, e
			}
			f, e := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if e != nil || math.IsNaN(f) || math.IsInf(f, 0) {
				return 0, fmt.Errorf("%s 必须是数字: %q", purpose, v)
			}
			return f, nil
		}
		switch name {
		case "-h", "--help", "/?":
			help = true
		case "-v", "--version", "-V":
			ver = true
		case "-o", "--out", "--output", "-out":
			v, e := val()
			if e != nil {
				return opt, nil, false, false, e
			}
			opt.outPath = v
		case "-w", "--width", "-width":
			f, e := parseFloat("--width")
			if e != nil {
				return opt, nil, false, false, e
			}
			opt.widthPt = f
		case "--margin", "-margin":
			f, e := parseFloat("--margin")
			if e != nil {
				return opt, nil, false, false, e
			}
			opt.marginTop, opt.marginBottom, opt.marginLeft, opt.marginRight = f, f, f, f
		case "--margin-top", "-margin-top":
			f, e := parseFloat("--margin-top")
			if e != nil {
				return opt, nil, false, false, e
			}
			opt.marginTop = f
		case "--margin-bottom", "-margin-bottom":
			f, e := parseFloat("--margin-bottom")
			if e != nil {
				return opt, nil, false, false, e
			}
			opt.marginBottom = f
		case "--margin-left", "-margin-left":
			f, e := parseFloat("--margin-left")
			if e != nil {
				return opt, nil, false, false, e
			}
			opt.marginLeft = f
		case "--margin-right", "-margin-right":
			f, e := parseFloat("--margin-right")
			if e != nil {
				return opt, nil, false, false, e
			}
			opt.marginRight = f
		case "--scale", "-scale":
			f, e := parseFloat("--scale")
			if e != nil {
				return opt, nil, false, false, e
			}
			opt.scale = f
		case "--wait", "-wait":
			f, e := parseFloat("--wait")
			if e != nil {
				return opt, nil, false, false, e
			}
			opt.waitMs = int(math.Round(f))
		case "--timeout", "-timeout":
			f, e := parseFloat("--timeout")
			if e != nil {
				return opt, nil, false, false, e
			}
			opt.timeoutSec = f
		case "--chrome", "-chrome":
			v, e := val()
			if e != nil {
				return opt, nil, false, false, e
			}
			opt.chromePath = v
		case "--background", "-background":
			if hasInline {
				opt.background = inline != "false" && inline != "0"
			} else {
				opt.background = true
			}
		case "--no-background", "-no-background":
			opt.background = false
		default:
			return opt, nil, false, false, fmt.Errorf("未知选项: %s", name)
		}
	}
	return opt, inputs, help, ver, nil
}

func validateOptions(opt options) error {
	if opt.widthPt < 50 || opt.widthPt > 20000 {
		return fmt.Errorf("--width %.1f 超出范围（50 ~ 20000 pt）", opt.widthPt)
	}
	margins := []struct {
		name string
		v    float64
	}{
		{"--margin-top", opt.marginTop},
		{"--margin-bottom", opt.marginBottom},
		{"--margin-left", opt.marginLeft},
		{"--margin-right", opt.marginRight},
	}
	for _, m := range margins {
		if m.v < 0 || m.v > 5000 {
			return fmt.Errorf("%s %.1f 超出范围（0 ~ 5000 pt）", m.name, m.v)
		}
	}
	if opt.widthPt-opt.marginLeft-opt.marginRight < 20 {
		return fmt.Errorf("页面可用宽度太小（页宽 %.1f − 左右边距 %.1f = %.1f pt），请加大 --width 或减小左右边距",
			opt.widthPt, opt.marginLeft+opt.marginRight, opt.widthPt-opt.marginLeft-opt.marginRight)
	}
	if opt.scale < 0.1 || opt.scale > 2 {
		return fmt.Errorf("--scale %.2f 超出范围（0.1 ~ 2）", opt.scale)
	}
	if opt.waitMs < 0 || opt.waitMs > 600000 {
		return fmt.Errorf("--wait %d 超出范围（0 ~ 600000 毫秒）", opt.waitMs)
	}
	if opt.timeoutSec < 1 || opt.timeoutSec > 3600 {
		return fmt.Errorf("--timeout %.1f 超出范围（1 ~ 3600 秒）", opt.timeoutSec)
	}
	return nil
}

// ---------------------------------------------------------------------------
// 输入解析
// ---------------------------------------------------------------------------

type inputSpec struct {
	raw      string // 原始参数（本地路径或 URL）
	url      string // 交给浏览器打开的地址
	filePath string // 本地文件的绝对路径；URL 输入时为空
	outPath  string // 输出 PDF 的绝对路径
}

// fileURL 把本地绝对路径转成 file:// 地址（正确转义空格、中文、# 等字符）。
func fileURL(abs string) string {
	p := filepath.ToSlash(abs)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}

func isURLInput(s string) bool {
	low := strings.ToLower(s)
	return strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") || strings.HasPrefix(low, "file://")
}

// defaultOutPath 按输入生成默认输出路径：同目录下「文件名_single.pdf」；URL 输入放当前目录。
func defaultOutPath(opt options, raw string) (string, error) {
	if opt.outPath != "" {
		abs, err := filepath.Abs(opt.outPath)
		if err != nil {
			return "", err
		}
		return abs, nil
	}
	if isURLInput(raw) {
		u, err := url.Parse(raw)
		if err != nil {
			return "", fmt.Errorf("无法解析地址 %q: %v", raw, err)
		}
		base := path.Base(u.Path)
		if base == "" || base == "." || base == "/" {
			base = u.Hostname()
		}
		base = strings.TrimSuffix(base, path.Ext(base))
		if base == "" {
			base = "page"
		}
		return filepath.Abs(base + "_single.pdf")
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", err
	}
	ext := filepath.Ext(abs)
	return strings.TrimSuffix(abs, ext) + "_single.pdf", nil
}

func resolveInputs(opt options, inputs []string) ([]inputSpec, error) {
	if len(inputs) > 1 && opt.outPath != "" {
		return nil, errors.New("-o / --out 只能用于单个输入文件")
	}
	specs := make([]inputSpec, 0, len(inputs))
	for _, raw := range inputs {
		out, err := defaultOutPath(opt, raw)
		if err != nil {
			return nil, err
		}
		if isURLInput(raw) {
			specs = append(specs, inputSpec{raw: raw, url: raw, outPath: out})
			continue
		}
		st, err := os.Stat(raw)
		if err != nil {
			return nil, fmt.Errorf("文件不存在: %s", raw)
		}
		if st.IsDir() {
			return nil, fmt.Errorf("输入的是文件夹而不是 HTML 文件: %s", raw)
		}
		abs, err := filepath.Abs(raw)
		if err != nil {
			return nil, err
		}
		if samePath(abs, out) {
			return nil, fmt.Errorf("输出路径不能与输入文件相同: %s", out)
		}
		specs = append(specs, inputSpec{raw: raw, url: fileURL(abs), filePath: abs, outPath: out})
	}
	return specs, nil
}

func samePath(a, b string) bool {
	aa, err1 := filepath.Abs(a)
	bb, err2 := filepath.Abs(b)
	if err1 != nil || err2 != nil {
		return false
	}
	return strings.EqualFold(filepath.Clean(aa), filepath.Clean(bb))
}

// ---------------------------------------------------------------------------
// 浏览器端：打印媒体模拟、等待就绪、测量内容高度
// ---------------------------------------------------------------------------

type measureResult struct {
	Height      float64 `json:"height"`      // 文档内容高度（CSS px，向上取整）
	InnerWidth  float64 `json:"innerWidth"`  // 布局视口宽度
	ClientWidth float64 `json:"clientWidth"` // 文档可视宽度（不含滚动条）
	ScrollWidth float64 `json:"scrollWidth"` // 文档横向溢出后的总宽度
}

// emulatePrint 把视口设为「页面可用宽度」，并把媒体类型切换为 print，
// 让网页的 @media print 样式参与排版，从而测得与正式打印一致的内容高度。
func emulatePrint(viewportW int64) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		if _, err := cdp.Call(ctx, t, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{
			Width:             viewportW,
			Height:            measureViewportH,
			DeviceScaleFactor: 1,
			Mobile:            false,
			ScreenOrientation: &emulation.ScreenOrientation{
				Type:  emulation.ScreenOrientationTypePortraitPrimary,
				Angle: 0,
			},
		}); err != nil {
			return err
		}
		_, err := cdp.Call(ctx, t, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Media: "print"})
		return err
	})
}

// stripPageCSSJS 移除网页自带的 @page 规则。
// 浏览器排版时网页的 @page margin / size 会覆盖打印参数：@page margin 会让
// --margin-* 失效，@page size 会按固定纸高强制分页。去掉它们后，纸张尺寸与
// 边距完全由本工具的 --width / --margin-* 决定。
const stripPageCSSJS = `(() => {
  const strip = (sheet) => {
    let rules;
    try { rules = sheet.cssRules; } catch (e) { return; }
    if (!rules) { return; }
    for (let i = rules.length - 1; i >= 0; i--) {
      const r = rules[i];
      const isPage = (typeof CSSPageRule !== 'undefined' && r instanceof CSSPageRule) ||
                     (r.constructor && r.constructor.name === 'CSSPageRule');
      if (isPage) {
        try { sheet.deleteRule(i); } catch (e) {}
      } else if (r.cssRules) {
        strip(r);
      }
    }
  };
  for (const sheet of Array.from(document.styleSheets || [])) { strip(sheet); }
  for (const sheet of Array.from(document.adoptedStyleSheets || [])) { strip(sheet); }
  return document.styleSheets.length;
})()`

// stripPageCSS 执行 stripPageCSSJS，去掉网页里的 @page 规则。
func stripPageCSS() chromedp.Action[chromedp.Void] {
	eval := chromedp.Evaluate[int](stripPageCSSJS)
	return chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		_, err := eval(ctx, t)
		return err
	})
}

// textFlowCSSJS 注入文本折行基础样式：恢复浏览器自然折行。
// 旧版模板或已导出的静态 HTML 可能带有全局 word-break:keep-all，会让长句
// 整段掉到下一行、行尾留下大段空白；导出前统一覆盖为自然折行，随后由
// protectCJKWordsJS 只对会被行尾拆开的中文词语做局部 nowrap 保护。
const textFlowCSSJS = `(() => {
  const style = document.createElement('style');
  style.id = 'html2singlepdf-text-flow';
  style.textContent = 'body{ word-break:normal !important; overflow-wrap:normal !important; }';
  (document.head || document.documentElement).appendChild(style);
  return true;
})()`

// resetTextFlowCSS 执行 textFlowCSSJS，恢复自然折行并覆盖页面里的 keep-all。
func resetTextFlowCSS() chromedp.Action[chromedp.Void] {
	eval := chromedp.Evaluate[bool](textFlowCSSJS)
	return chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		_, err := eval(ctx, t)
		return err
	})
}

// protectCJKWordsJS 只对「被行尾拆开的中文词语」加 nowrap，使其整体移到下一行。
// 使用 Intl.Segmenter 分词后逐词检测是否跨行；未跨行的词不动，因此保留浏览器
// 自然折行和满行效果，不会出现全局 keep-all 的大段行尾空白。
const protectCJKWordsJS = `(() => {
  if (!window.Intl || !Intl.Segmenter) { return 0; }
  const segmenter = new Intl.Segmenter('zh-CN', { granularity: 'word' });
  const cjk = /[\u3400-\u9fff]/;
  const skipTags = { SCRIPT: 1, STYLE: 1, NOSCRIPT: 1, TEXTAREA: 1, OPTION: 1, INPUT: 1 };
  let total = 0;
  for (let iter = 0; iter < 12; iter++) {
    const nodes = [];
    const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT, {
      acceptNode(n) {
        if (!n.nodeValue || !n.nodeValue.trim()) { return NodeFilter.FILTER_REJECT; }
        const p = n.parentElement;
        if (!p || skipTags[p.tagName]) { return NodeFilter.FILTER_REJECT; }
        if (p.closest && p.closest('.ai-note, [data-ai-note]')) { return NodeFilter.FILTER_REJECT; }
        if (!cjk.test(n.nodeValue)) { return NodeFilter.FILTER_REJECT; }
        return NodeFilter.FILTER_ACCEPT;
      }
    });
    while (walker.nextNode()) { nodes.push(walker.currentNode); }
    let changed = 0;
    for (const node of nodes) {
      const segs = Array.from(segmenter.segment(node.nodeValue));
      let offset = 0;
      const badFlags = [];
      let hasBad = false;
      for (const seg of segs) {
        const str = seg.segment;
        const start = offset;
        const end = offset + str.length;
        offset = end;
        let isBad = false;
        if (seg.isWordLike && str.length >= 2 && cjk.test(str)) {
          try {
            const r = document.createRange();
            r.setStart(node, start);
            r.setEnd(node, end);
            const rects = Array.from(r.getClientRects()).filter(x => x.width > 0.1 && x.height > 0.1);
            if (rects.length > 1) {
              const tops = new Set(rects.map(x => Math.round(x.top * 2)));
              if (tops.size > 1) { isBad = true; }
            }
          } catch (e) {}
        }
        badFlags.push(isBad);
        if (isBad) { hasBad = true; }
      }
      if (!hasBad) { continue; }
      const frag = document.createDocumentFragment();
      for (let i = 0; i < segs.length; i++) {
        const s = segs[i].segment;
        if (badFlags[i]) {
          const span = document.createElement('span');
          span.style.whiteSpace = 'nowrap';
          span.textContent = s;
          frag.appendChild(span);
        } else {
          frag.appendChild(document.createTextNode(s));
        }
      }
      node.parentNode.replaceChild(frag, node);
      changed++;
      total++;
    }
    if (!changed) { break; }
  }
  return total;
})()`

// protectCJKWords 执行 protectCJKWordsJS，对跨行的中文词语做局部不拆行保护。
func protectCJKWords() chromedp.Action[chromedp.Void] {
	eval := chromedp.Evaluate[int](protectCJKWordsJS)
	return chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		_, err := eval(ctx, t)
		return err
	})
}

// waitReadyJS 等待字体就绪、图片加载完成（同时把懒加载图片改为立即加载）以及两帧渲染。
const waitReadyJS = `(async () => {
  try { if (document.fonts && document.fonts.ready) { await document.fonts.ready; } } catch (e) {}
  const imgs = Array.from(document.images || []);
  for (const img of imgs) {
    if (img.loading === 'lazy') { img.loading = 'eager'; }
  }
  await Promise.all(imgs.map(img => {
    if (img.complete) { return Promise.resolve(); }
    return new Promise(resolve => {
      let done = false;
      const finish = () => { if (!done) { done = true; resolve(); } };
      img.addEventListener('load', finish, { once: true });
      img.addEventListener('error', finish, { once: true });
      setTimeout(finish, 5000);
    });
  }));
  await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
  return true;
})()`

// waitReady 执行 waitReadyJS 并丢弃布尔结果，供 chromedp.Do 串接使用。
func waitReady() chromedp.Action[chromedp.Void] {
	eval := chromedp.Evaluate[bool](waitReadyJS, chromedp.EvalAwaitPromise)
	return chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		_, err := eval(ctx, t)
		return err
	})
}

// measureJS 返回文档实际占用高度：取根元素、body 的滚动高度与外框底边中的最大值。
const measureJS = `(() => {
  const de = document.documentElement;
  const b = document.body;
  const scrollY = window.scrollY || 0;
  let h = 0;
  if (de) {
    h = Math.max(h, de.scrollHeight, de.offsetHeight);
    const r = de.getBoundingClientRect();
    h = Math.max(h, r.bottom + scrollY);
  }
  if (b) {
    h = Math.max(h, b.scrollHeight);
    const r = b.getBoundingClientRect();
    h = Math.max(h, r.bottom + scrollY);
  }
  return {
    height: Math.ceil(h),
    innerWidth: window.innerWidth,
    clientWidth: de ? de.clientWidth : 0,
    scrollWidth: Math.max(de ? de.scrollWidth : 0, b ? b.scrollWidth : 0)
  };
})()`

// ---------------------------------------------------------------------------
// 转换
// ---------------------------------------------------------------------------

type converter struct {
	browserCtx    context.Context
	cancelBrowser context.CancelFunc
	cancelAlloc   context.CancelFunc
	opt           options
}

func newConverter(opt options) (*converter, error) {
	allocOpts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.Flag("allow-file-access-from-files", true),
		chromedp.Flag("disable-gpu", true),
	)
	if opt.chromePath != "" {
		if st, err := os.Stat(opt.chromePath); err != nil || st.IsDir() {
			return nil, fmt.Errorf("找不到指定的浏览器可执行文件: %s", opt.chromePath)
		}
		allocOpts = append(allocOpts, chromedp.ExecPath(opt.chromePath))
	}
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(context.Background(), allocOpts...)
	browserCtx, cancelBrowser := chromedp.NewContext(allocCtx)
	// 用无超时的上下文启动浏览器；超时只限制单个页面的操作（见 convertOne）。
	if err := chromedp.Do(browserCtx); err != nil {
		cancelBrowser()
		cancelAlloc()
		return nil, fmt.Errorf("无法启动无头浏览器（需要本机安装 Chrome 或 Edge，也可用 --chrome 指定可执行文件）: %v", err)
	}
	return &converter{
		browserCtx:    browserCtx,
		cancelBrowser: cancelBrowser,
		cancelAlloc:   cancelAlloc,
		opt:           opt,
	}, nil
}

func (c *converter) close() {
	c.cancelBrowser()
	c.cancelAlloc()
}

type convertResult struct {
	outPath     string
	pageW       float64 // pt
	pageH       float64 // pt
	contentH    float64 // 内容高度（pt，缩放后）
	layoutW     float64 // 排版用的内容宽度（CSS px）
	overflowPx  float64 // 内容横向超出排版宽度的像素数（>0 表示右侧可能被裁切）
	attempts    int     // 打印尝试次数（>1 表示自动加高过页高）
	extraHeight float64 // 重试时额外增加的页高（pt）
}

// countPDFPages 统计 Chrome 生成的 PDF 中的页面对象数量。
// Chrome 的 PDF 写出器把页面字典明文存储，/Type /Page 的数量即页数（/Pages 不会误匹配）。
var pageObjRe = regexp.MustCompile(`/Type\s*/Page\b`)

func countPDFPages(data []byte) int {
	return len(pageObjRe.FindAllIndex(data, -1))
}

func ptr[T any](v T) *T { return &v }

// printOnce 以指定的页面高度（pt）打印当前页面，返回 PDF 数据与页数。
func (c *converter) printOnce(ctx context.Context, pageHpt float64) ([]byte, int, error) {
	opt := c.opt
	mt, mb := opt.marginTop/ptPerInch, opt.marginBottom/ptPerInch
	ml, mr := opt.marginLeft/ptPerInch, opt.marginRight/ptPerInch
	params := page.PrintToPDFParams{
		Landscape:           ptr(false),
		DisplayHeaderFooter: ptr(false),
		PrintBackground:     ptr(opt.background),
		Scale:               opt.scale,
		PaperWidth:          opt.widthPt / ptPerInch,
		PaperHeight:         pageHpt / ptPerInch,
		MarginTop:           &mt,
		MarginBottom:        &mb,
		MarginLeft:          &ml,
		MarginRight:         &mr,
		PreferCSSPageSize:   ptr(false),
	}
	pdf, err := chromedp.Run(ctx, func(ctx context.Context, t *chromedp.Target) ([]byte, error) {
		res, err := cdp.Call(ctx, t, page.PrintToPDF, params)
		if err != nil {
			return nil, err
		}
		return res.Data, nil
	})
	if err != nil {
		return nil, 0, fmt.Errorf("打印 PDF 失败: %v", err)
	}
	if len(pdf) == 0 {
		return nil, 0, errors.New("浏览器返回了空的 PDF 数据")
	}
	return pdf, countPDFPages(pdf), nil
}

func (c *converter) convertOne(ctx context.Context, spec inputSpec) (*convertResult, error) {
	opt := c.opt

	// 1. 计算排版宽度（CSS px）
	contentWPt := opt.widthPt - opt.marginLeft - opt.marginRight
	// 缩放时浏览器按「纸面宽度 ÷ 缩放倍率」排版，所以测量视口要同步放大。
	layoutWPt := contentWPt / opt.scale
	layoutW := layoutWPt * pxPerPt
	viewportW := int64(math.Round(layoutW))
	if viewportW < 1 {
		viewportW = 1
	}

	// 2. 新建标签页并限时执行
	tabCtx, cancelTab := chromedp.NewContext(c.browserCtx)
	defer cancelTab()
	tctx, cancelTimeout := context.WithTimeout(tabCtx, time.Duration(opt.timeoutSec*float64(time.Second)))
	defer cancelTimeout()

	if err := chromedp.Do(tctx,
		emulatePrint(viewportW),
		chromedp.Navigate(spec.url),
		stripPageCSS(),
		resetTextFlowCSS(),
		waitReady(),
	); err != nil {
		return nil, fmt.Errorf("加载页面失败: %s", friendlyBrowserError(err))
	}

	// 3. 可选的额外等待（等 JS 异步渲染），等待后再确认一次资源就绪
	if opt.waitMs > 0 {
		if err := chromedp.Do(tctx,
			chromedp.Sleep(time.Duration(opt.waitMs)*time.Millisecond),
			waitReady(),
		); err != nil {
			return nil, fmt.Errorf("等待页面渲染失败: %s", friendlyBrowserError(err))
		}
	}

	// 4. 局部保护会被行尾拆开的中文词语（只调整个别跨行词，不改变整体折行）
	if _, err := chromedp.Run(tctx, protectCJKWords()); err != nil {
		// 折词保护属于排版优化，失败时保持浏览器自然折行继续导出
	}

	// 5. 测量文档内容高度
	m, err := chromedp.Run(tctx, chromedp.Evaluate[measureResult](measureJS))
	if err != nil {
		return nil, fmt.Errorf("测量页面高度失败（页面可能渲染过于复杂或尺寸过大）: %s", friendlyBrowserError(err))
	}
	contentHpx := m.Height
	if contentHpx < 1 {
		contentHpx = 1
	}
	// CSS px → pt（缩放后）
	contentHpt := contentHpx * 0.75 * opt.scale

	// 6. 打印成单页：页高 = 内容高度 + 上下边距 + 安全余量。
	//    若实测高度偏小导致溢出到第 2 页，则按比例加高内容区重试。
	extraFactors := []float64{0, 0.03, 0.08, 0.15, 0.3, 0.5, 0.8, 1.2}
	var pdf []byte
	var pageHpt, extra float64
	var pages, attempts int
	for _, f := range extraFactors {
		attempts++
		extra = contentHpt * f
		pageHpt = contentHpt + extra + opt.marginTop + opt.marginBottom + pageHeightSlackPt
		pdf, pages, err = c.printOnce(tctx, pageHpt)
		if err != nil {
			return nil, err
		}
		if pages == 1 {
			break
		}
	}
	if pages != 1 {
		if pages <= 0 {
			return nil, errors.New("生成结果不是有效的 PDF（未能解析出页面）")
		}
		return nil, fmt.Errorf("生成结果共 %d 页，无法合并为一页（页面可能含强制分页样式，或依赖 100vh 等视口高度）；可尝试调大 --width", pages)
	}
	if pageHpt > maxPageHeightPt {
		fmt.Fprintf(os.Stderr, "提示: 输出页高 %.0f pt 超过 200 英寸（14400 pt，PDF 规范建议上限），部分阅读器显示可能较慢或异常；可减小 --scale 或加宽页面。\n", pageHpt)
	}

	// 7. 原子写入输出文件
	if err := writeFileAtomic(spec.outPath, pdf); err != nil {
		return nil, err
	}

	overflow := m.ScrollWidth - m.ClientWidth
	if overflow < 0 {
		overflow = 0
	}
	return &convertResult{
		outPath:     spec.outPath,
		pageW:       opt.widthPt,
		pageH:       pageHpt,
		contentH:    contentHpt + extra,
		layoutW:     layoutW,
		overflowPx:  overflow,
		attempts:    attempts,
		extraHeight: extra,
	}, nil
}

func friendlyBrowserError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("超时（可加大 --timeout，或用 --wait 等待异步内容）")
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("已取消")
	}
	return err
}

func writeFileAtomic(outPath string, data []byte) error {
	outDir := filepath.Dir(outPath)
	if outDir != "" && outDir != "." {
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			return fmt.Errorf("无法创建输出目录: %v", err)
		}
	}
	tmp, err := os.CreateTemp(outDir, ".html2singlepdf-*.tmp")
	if err != nil {
		return fmt.Errorf("无法在输出目录创建临时文件: %v", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("写入 PDF 失败: %v", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("写入 PDF 失败: %v", err)
	}
	if err := os.Rename(tmpName, outPath); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("保存输出文件失败: %v", err)
	}
	return nil
}

func formatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit && exp < 3; v /= unit {
		div *= unit
		exp++
	}
	units := []string{"KB", "MB", "GB", "TB"}
	return fmt.Sprintf("%.1f %s", float64(n)/float64(div), units[exp])
}

// ---------------------------------------------------------------------------
// 主流程
// ---------------------------------------------------------------------------

func run() int {
	opt, inputs, showHelp, showVersion, err := parseArgs(os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "参数错误: %v\n\n%s", err, usageText)
		return 2
	}
	if showHelp {
		fmt.Print(usageText)
		return 0
	}
	if showVersion {
		fmt.Printf("html2singlepdf %s\n", version)
		return 0
	}
	if len(inputs) == 0 {
		if consoleProcessCount() > 0 {
			fmt.Print("请将 HTML 文件拖入本窗口，或输入文件路径后按回车：")
			reader := bufio.NewReader(os.Stdin)
			line, _ := reader.ReadString('\n')
			line = strings.TrimSpace(strings.Trim(strings.TrimSpace(line), `"`))
			if line != "" {
				inputs = []string{line}
			}
		}
		if len(inputs) == 0 {
			fmt.Print(usageText)
			return 2
		}
	}
	if err := validateOptions(opt); err != nil {
		fmt.Fprintf(os.Stderr, "参数错误: %v\n", err)
		return 2
	}
	specs, err := resolveInputs(opt, inputs)
	if err != nil {
		fmt.Fprintf(os.Stderr, "参数错误: %v\n", err)
		return 2
	}

	conv, err := newConverter(opt)
	if err != nil {
		fmt.Fprintf(os.Stderr, "失败: %v\n", err)
		return 1
	}
	defer conv.close()

	failed := 0
	for _, spec := range specs {
		start := time.Now()
		res, err := conv.convertOne(context.Background(), spec)
		if err != nil {
			failed++
			fmt.Fprintf(os.Stderr, "失败: %s: %v\n", spec.raw, err)
			continue
		}
		st, _ := os.Stat(res.outPath)
		var size int64
		if st != nil {
			size = st.Size()
		}
		fmt.Printf("输出: %s\n", res.outPath)
		fmt.Printf("完成: 1 页 | 页面 %.1f × %.1f pt（%.1f × %.1f mm）| %s | 用时 %.1fs\n",
			res.pageW, res.pageH,
			res.pageW*25.4/72, res.pageH*25.4/72, formatBytes(size), time.Since(start).Seconds())
		extraNote := ""
		if res.extraHeight > 0.01 {
			extraNote = fmt.Sprintf("（自动加高 %.1f pt，共尝试 %d 次）", res.extraHeight, res.attempts)
		}
		fmt.Printf("排版: 边距 上%.1f / 下%.1f / 左%.1f / 右%.1f pt | 内容高度 %.1f pt%s\n",
			opt.marginTop, opt.marginBottom, opt.marginLeft, opt.marginRight, res.contentH, extraNote)
		if res.overflowPx > 1 {
			fmt.Fprintf(os.Stderr, "提示: 内容宽度超出页面可用宽度约 %.0f px，右侧可能被裁切；可加大 --width 或减小 --scale。\n", res.overflowPx)
		}
	}
	if failed > 0 {
		return 1
	}
	return 0
}

func main() {
	setConsoleUTF8()
	code := run()
	// 双击或拖拽到 exe 启动时，窗口会在结束后立即关闭，这里暂停以便查看结果
	if consoleProcessCount() == 1 {
		fmt.Print("\n按回车键退出...")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	}
	os.Exit(code)
}

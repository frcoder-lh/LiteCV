# html2singlepdf

把 HTML 转成**一页 PDF**：页高随内容自适应，不分页。上下边距默认各 **10mm**（约 28.3pt），页宽默认 A4 宽（210mm ≈ 595.3pt）。输出为矢量 PDF，文字可选中、可搜索。

原理：调用本机的 Chrome / Edge（无头模式）以「打印」媒体加载 HTML，按页面可用宽度排版并测量文档实际高度，再把纸张高度设为「内容高度 + 上下边距」，一次性打印成单页。

## 快速使用

```powershell
# 1. 普通转换（默认在 HTML 同目录生成「文件名_single.pdf」）
#    页宽 595.3pt（A4 宽），上下边距各 10mm，页高自动
.\html2singlepdf.exe 简历.html

# 2. 指定输出路径
.\html2singlepdf.exe -o D:\out\简历单页.pdf D:\docs\简历.html

# 3. 修改上下边距（各 40pt），或一次设置四边边距
.\html2singlepdf.exe --margin-top 40 --margin-bottom 40 简历.html
.\html2singlepdf.exe --margin 30 简历.html

# 4. 自定义页宽、整体缩放
.\html2singlepdf.exe -w 800 --scale 0.9 报告.html

# 5. 等页面异步内容渲染完再导出
.\html2singlepdf.exe --wait 1500 看板.html

# 6. 一次转换多个文件（各自输出「文件名_single.pdf」）
.\html2singlepdf.exe a.html b.html

# 7. 直接转换网址
.\html2singlepdf.exe https://example.com/page.html
```

也可以把一个或多个 HTML 文件**直接拖到 exe 图标上**，结果保存在 HTML 同目录，结束后窗口会暂停显示结果。

## 参数

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `-o, --out <文件>` | `文件名_single.pdf` | 输出 PDF 路径；只能用于单个输入 |
| `-w, --width <pt>` | `595.3`（A4 宽 210mm） | 页面宽度（单位 pt，1pt = 1/72 英寸）；**包含左右边距** |
| `--margin-top <pt>` | `28.3`（10mm） | 上边距 |
| `--margin-bottom <pt>` | `28.3`（10mm） | 下边距 |
| `--margin <pt>` | | 同时设置上、下、左、右四个边距；按书写顺序生效，后面的单项设置优先 |
| `--margin-left <pt>` | `0` | 左边距 |
| `--margin-right <pt>` | `0` | 右边距 |
| `--scale <倍率>` | `1` | 整体缩放倍率（0.1 ~ 2） |
| `--wait <毫秒>` | `0` | 页面加载完成后再等待的时间，用于等 JS 异步渲染的内容 |
| `--timeout <秒>` | `120` | 单个页面的加载与打印超时 |
| `--no-background` | 打印背景 | 不打印网页的背景色与背景图 |
| `--chrome <路径>` | 自动查找 | 指定 Chrome / Edge 可执行文件 |
| `-v, --version` | | 显示版本 |
| `-h, --help` | | 显示帮助 |

参数可以写在文件名前面或后面，`-w 595` 与 `--width=595` 两种写法都支持。

## 排版规则

1. **始终只有一页**：页高 = 内容高度 + 上边距 + 下边距（+ 1pt 安全余量），自动计算。
2. **使用打印媒体**：以 `@media print` 样式排版，网页为打印隐藏的工具栏、改过的版式都会生效。
3. **网页的 `@page` 规则会被移除**：网页自带的 `@page { margin: 0 }` 会盖掉打印边距、`@page { size: A4 }` 会按固定纸高强制分页；工具在导出前把它们删掉，纸张尺寸与边距完全由命令行参数决定。网页元素自身的内边距（如 `.page { padding: 0 17mm }`）照常保留。
4. **内容可用宽度** = `--width` − 左边距 − 右边距；左右自带内边距的页面可保持左右边距为 0。
5. **背景默认打印**：保留网页背景色、背景图；不需要时加 `--no-background`。
6. **溢出自动兜底**：若浏览器实测高度偏小导致结果超过 1 页，会按比例加高内容区重试；若页面含强制分页样式（如 `break-before: page`）仍无法合并为一页，则报错提示。
7. **中文不拆词**：导出时先覆盖页面自带的 `word-break:keep-all`、恢复浏览器自然折行，再用 `Intl.Segmenter` 分词检测「正好被行尾拆开的中文词语」，只给这些词加 `white-space:nowrap` 使其整体移到下一行，避免「知识库」被拆成「知 / 识库」导致复制或 PDF 文本提取出现空格；不会像全局 `keep-all` 那样把整句长句挪到下一行、在行尾留下大段空白。
8. **横向溢出提示**：内容宽度超出页面可用宽度时会在终端提示（右侧可能被裁切），可加大 `--width` 或减小 `--scale`。

## 输出尺寸怎么算

- **页宽** = `--width`（默认 595.28pt = 210mm）。
- **页高** = 内容高度（CSS px × 0.75 × `--scale`，pt） + 上边距 + 下边距 + 1pt 余量。
- 例：示例 `samples/示例.html` 在默认参数下输出 595.3 × 408.7pt（210 × 144.2mm）。
- 实际 PDF 的 MediaBox 由 Chrome 按 1/300 英寸取整，与报出的尺寸可能相差不到 0.5pt；边距也会被 Chrome 取整到整数 CSS 像素（误差 < 1px，约 0.3mm），例如默认的 10mm（37.8px）实际按 37px（27.75pt ≈ 9.79mm）绘制。

## 注意事项

- **需要本机安装 Chrome 或 Edge**（Windows 10/11 一般自带 Edge），无需联网、无需额外驱动；找不到时可用 `--chrome` 指定路径。
- **`@page` 移除范围**：可移除内联 `<style>`、本地文件与同源外链样式表里的 `@page` 规则；跨域外链样式表中的 `@page` 无法读取，可能仍会影响分页。
- **动态内容**：由 JS 异步渲染的内容默认在 `load` 之后立刻测量，可能尚未出现，可配合 `--wait <毫秒>` 等待。
- **懒加载图片**：工具会把 `<img loading="lazy">` 临时改为立即加载再等待加载完成；由第三方脚本控制的懒加载请配合 `--wait`。
- **超大单页**：输出页高超过 200 英寸（14400pt，PDF 规范建议上限）时仍会生成，但部分阅读器显示可能较慢或异常；可减小 `--scale` 或加宽页面。
- **视口相关布局**：页面若依赖 `100vh` 等视口高度，或含强制分页样式，可能无法合成一页（会报错提示）。
- 未签名 exe 首次运行可能被 SmartScreen 提示，选择「更多信息 → 仍要运行」即可；也可以按下方步骤自行编译。

## 自行编译

需要 Go 1.25+（chromedp v0.24.8 要求 Go 1.25；Go 1.21+ 会自动下载工具链），纯 Go 无 CGO：

```powershell
go mod tidy
go build -trimpath -ldflags "-s -w" -o html2singlepdf.exe .
```

## 目录结构

```
html2singlepdf/
├─ html2singlepdf.exe        # 可直接运行的成品（Windows）
├─ main.go                   # 主程序：参数解析、浏览器控制、测量、打印
├─ console_windows.go        # Windows 控制台 UTF-8 与拖拽暂停
├─ console_other.go          # 非 Windows 平台空实现
├─ go.mod / go.sum
├─ README.md
└─ samples/
   ├─ 示例.html              # 示例 HTML（自带 @page margin:0，用于演示中和效果）
   └─ 示例-单页.pdf          # 由示例.html 按默认参数转换后的单页结果
```
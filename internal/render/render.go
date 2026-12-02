// Package render 是展示层：只在渲染输出时脱敏。
// 它与 logx 的落盘是两条独立路径——这里脱了敏，日志文件里仍是原值。
package render

import "gosvc/internal/mask"

// View 把响应体渲染成展示视图：敏感字段打星。
func View(body []byte) []byte {
	return mask.ApplyDisplay(body)
}

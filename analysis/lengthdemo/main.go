// lengthdemo 用可运行的例子证明：UTF-8 字节上限与字符（rune）上限是两种语义，
// 把“N 个字符”的产品规则按 len(string) 的字节数实现，必然按语言区别对待。
package main

import (
	"fmt"
	"unicode/utf8"
)

// byteCheck 是当前线上行为：Go 的 len(string) 返回 UTF-8 字节数。
func byteCheck(s string, limit int) bool { return len(s) <= limit }

// charCheck 是产品语义：上限 N 个字，应按 rune（码点）计数。
func charCheck(s string, limit int) bool { return utf8.RuneCountInString(s) <= limit }

type group struct {
	label string
	b     int // 该书写系统每个字符的 UTF-8 字节数
}

func main() {
	// 1. 题目复现：上限 10，五个字的中文 vs 五个字符的英文。
	fmt.Println("== 1. 案例复现：产品规则为“上限 10 个字符” ==")
	for _, c := range []struct {
		name, s string
	}{
		{"中文昵称", "欧阳娜娜娜"}, // 5 个汉字（复姓+三字名）
		{"英文昵称", "alice"},        // 5 个 ASCII 字符
	} {
		fmt.Printf("%-8s value=%-12q chars=%2d bytes=%2d  字节校验通过=%-5v 字符校验通过=%v\n",
			c.name, c.s, utf8.RuneCountInString(c.s), len(c.s),
			byteCheck(c.s, 10), charCheck(c.s, 10))
	}

	// 2. 有效字符上限：字节语义下 n 个同质字符占 bn 字节，
	// 能通过的最大字符数 n* = max{n: bn <= L} = floor(L/b)，随 b 变化。
	groups := []group{
		{"英语 / ASCII（1 字节/字）", 1},
		{"西里尔 / 阿拉伯文（2 字节/字）", 2},
		{"中文等 CJK（3 字节/字）", 3},
		{"Emoji / 四字节文字（4 字节/字）", 4},
	}
	fmt.Println("\n== 2. 同一上限在不同语言下实际允许的字符数 = floor(L/b) ==")
	fmt.Printf("%-32s %6s %10s %10s\n", "语言组", "b", "L=10", "L=20")
	for _, g := range groups {
		fmt.Printf("%-32s %6d %10d %10d\n", g.label, g.b, 10/g.b, 20/g.b)
	}
	fmt.Println("（字符语义下所有语言恒为 10 / 20，不随语言变化）")

	// 3. 均匀分布 U(1..L)（仅看字符合法请求）下的理论误拒率：
	// P(误拒 | n<=L) = 1 - floor(L/b)/L。
	fmt.Println("\n== 3. 字符合法请求被字节校验误拒的理论比例（长度均匀分布）==")
	fmt.Printf("%-32s %10s %10s\n", "语言组", "L=10", "L=20")
	for _, g := range groups {
		f10 := 1.0 - float64(10/g.b)/10.0
		f20 := 1.0 - float64(20/g.b)/20.0
		fmt.Printf("%-32s %9.1f%% %9.1f%%\n", g.label, f10*100, f20*100)
	}

	// 4. 混合书写系统的一般规则：接受条件是 Σ b_i <= L，而不是字符数 <= L。
	fmt.Println("\n== 4. 混合字符串示例（L=10）==")
	for _, s := range []string{"abc张三", "😀😀😀"} {
		fmt.Printf("value=%q chars=%d bytes=%d 字节校验=%v 字符校验=%v\n",
			s, utf8.RuneCountInString(s), len(s), byteCheck(s, 10), charCheck(s, 10))
	}
}

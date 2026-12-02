// Command startupreport 打印四组依赖启动耗时的首次失败率与启动日志抽检。
package main

import (
	"fmt"
	"gosvc/internal/startup"
)

func main() {
	rep := startup.Run(startup.ExampleGroups(), startup.DefaultOptions())
	fmt.Print(rep.String())
}

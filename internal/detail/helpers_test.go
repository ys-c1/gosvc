package detail

import (
	"net/url"

	"gosvc/internal/model"
)

// newCtxFor 构造一个带路径变量与 query 的测试上下文。
func newCtxFor(id, rawQuery string) *model.Ctx {
	q, _ := url.ParseQuery(rawQuery)
	r := &model.Req{
		Method: "GET",
		Path:   "/orders/" + id + "/detail",
		Query:  q,
		Vars:   map[string]string{"id": id},
		Token:  "t-demo",
	}
	return model.NewCtx(r)
}

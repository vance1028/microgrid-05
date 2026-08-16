package api

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"microgrid-duty/internal/app"
	"microgrid-duty/internal/domain"
)

// classified is every failure the HTTP layer promises to classify, with the status it
// promises to answer with.
var classified = []struct {
	name string
	err  error
	want int
}{
	{"not found", app.ErrNotFound, http.StatusNotFound},
	{"not applicable", app.ErrNotApplicable, http.StatusConflict},
	{"invalid mode transition", domain.ErrInvalidTransition, http.StatusConflict},
	{"invalid battery state", domain.ErrInvalidBatteryState, http.StatusConflict},
	{"maintenance forbidden", domain.ErrMaintenanceForbidden, http.StatusConflict},
	{"maintenance needs two", domain.ErrMaintenanceNeedsTwo, http.StatusConflict},
	{"must discharge first", domain.ErrMustDischargeFirst, http.StatusConflict},
	{"lower priority", domain.ErrLowerPriority, http.StatusConflict},
	{"compartment busy", domain.ErrCompartmentBusy, http.StatusConflict},
}

// TestStatusClassifiesEverySentinel states the plain half of the contract.
func TestStatusClassifiesEverySentinel(t *testing.T) {
	for _, c := range classified {
		if got := statusFor(c.err); got != c.want {
			t.Errorf("%s: 直接分类得到 %d，想要 %d", c.name, got, c.want)
		}
	}
}

// TestStatusClassifiesThroughAnyDepthOfWrapping states the other plain half: a failure
// does not stop being what it is because a layer above added a sentence.
func TestStatusClassifiesThroughAnyDepthOfWrapping(t *testing.T) {
	for _, c := range classified {
		wrapped := fmt.Errorf("电池舱 batt-2: %w", c.err)
		if got := statusFor(wrapped); got != c.want {
			t.Errorf("%s: 包一层后分类得到 %d，想要 %d", c.name, got, c.want)
		}
		twice := fmt.Errorf("值班长处置失败: %w", wrapped)
		if got := statusFor(twice); got != c.want {
			t.Errorf("%s: 包两层后分类得到 %d，想要 %d", c.name, got, c.want)
		}
		thrice := fmt.Errorf("接入层: %w", twice)
		if got := statusFor(thrice); got != c.want {
			t.Errorf("%s: 包三层后分类得到 %d，想要 %d", c.name, got, c.want)
		}
	}
}

// TestStatusDoesNotClassifyByWording is the point of this file.
//
// A failure is classified by what it **is**, never by what it reads like. A message that
// happens to repeat a rule's wording - a message rebuilt from a log line, read back out of
// a store, or written by hand while quoting the rule it is about - is not that rule being
// broken, and answering 409 to it would tell the caller to retry against a conflict that
// never happened.
func TestStatusDoesNotClassifyByWording(t *testing.T) {
	for _, c := range classified {
		// Exactly the sentinel's wording, but not the sentinel.
		lookalike := errors.New(c.err.Error())
		if got := statusFor(lookalike); got != http.StatusBadRequest {
			t.Errorf("%s: 一个只是照抄了这句话、并不是该失败的错误被分类成 %d，想要 %d",
				c.name, got, http.StatusBadRequest)
		}
		// The wording quoted inside a larger sentence.
		quoted := errors.New("配置校验失败：规则 “" + c.err.Error() + "” 未启用")
		if got := statusFor(quoted); got != http.StatusBadRequest {
			t.Errorf("%s: 一个引用了这句话的配置错误被分类成 %d，想要 %d",
				c.name, got, http.StatusBadRequest)
		}
	}
}

// TestStatusFallsBackToBadRequest states the default.
func TestStatusFallsBackToBadRequest(t *testing.T) {
	for _, err := range []error{
		errors.New("boom"),
		errors.New(""),
		fmt.Errorf("解析请求体失败: %w", errors.New("unexpected end of JSON input")),
		errors.New("温度读数超出量程"),
	} {
		if got := statusFor(err); got != http.StatusBadRequest {
			t.Errorf("%q 分类成 %d，想要 %d", err, got, http.StatusBadRequest)
		}
	}
}

// TestStatusIsNotDecidedByAnotherSentinelsWording pins the cross-classification down: two
// rules whose wording overlaps must still be told apart by identity, and neither may be
// answered for by the other's text.
func TestStatusIsNotDecidedByAnotherSentinelsWording(t *testing.T) {
	// "not found" is a phrase that turns up inside all sorts of unrelated messages.
	for _, text := range []string{
		"配置文件 config/config.json not found，已使用默认值",
		"sampler for compartment batt-9 not found in registry",
		"metric label not found，跳过上报",
	} {
		if got := statusFor(errors.New(text)); got != http.StatusBadRequest {
			t.Errorf("%q 分类成 %d，想要 %d——它只是提到了这几个字，并不是「找不到对象」",
				text, got, http.StatusBadRequest)
		}
	}
}

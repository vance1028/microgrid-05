# Bug Reproduction

## 包的性质

当前 test_model_fix 保存的是被测模型修复后的结果源码，不是初始含 Bug 源码。要复现原始缺陷，必须检出下面固定的 parent SHA；不要在当前修复结果源码上期待重新出现修复前失败。生成系统使用的可信验证补丁和完整验证日志仅在本地留存，不提交到结果分支。

## 问题现象

黑启动发起之后，报告台账上留下的是「黑启动监视在首次巡检前被取消」，而那次 POST /api/grid/blackstart 是正常返回 202 的——没有人取消过什么，客户端也没有断开。结果构网时限那一段时间里根本没有人在看着。帮我定位根因。

约定是：黑启动的响应要马上发出去，构网时限则由一段后台守望盯着，不需要调用方轮询；守望做完首次巡检会在报告台账上记一条 blackstart_watch_tick，如果它是在首次巡检之前就被叫停的，则记一条 blackstart_watch_stopped，这两条记录正是用来区分「守望真的跑了」和「守望根本没机会跑」的。现在的表现：

1. 一次正常返回 202 的黑启动之后，台账上记的是 blackstart_watch_stopped，本该是 blackstart_watch_tick；
2. 连着做四次黑启动，四次都是 stopped；
3. 首次巡检本来只等 30 毫秒，连这 30 毫秒都等不到；
4. 等 700 毫秒再读一次台账，还是 stopped，不会变成 tick；
5. 响应没有被拖慢——这一条反而是对的；
6. 电网状态也没有被守望改动——这一条也是对的；
7. 请求本身返回 202、状态码与响应体一切正常，其余 21 次请求与正常时一模一样；
8. go vet 一声不响。

复现：POST /api/grid/blackstart，随后 GET /api/reports，看最后一条记录是哪一个。

请给出根因：说清为什么一次正常返回的请求反而让守望报出「被取消」、为什么连 30 毫秒的首次巡检都等不到、为什么再多等一会儿也不会变成 tick、为什么「响应没被拖慢」和「电网状态没被改动」这两条反而正常、为什么 go vet 一声不响、以及这个错误在什么情况下会侥幸不出现，并指出具体是哪个文件、哪个函数、哪一行造成的。

不要改目标仓库的任何文件，只要定位与说明。

## 含 Bug 版本

- 仓库：vance1028/microgrid-05
- 仓库地址：https://github.com/vance1028/microgrid-05.git
- parent SHA：5b401b89b0859e6b9534c25c411212ee83080ad9

## 复现步骤

```bash
git clone -- https://github.com/vance1028/microgrid-05.git bug-repro
cd bug-repro
git checkout --detach 5b401b89b0859e6b9534c25c411212ee83080ad9
go test ./internal/api/ -run TestWatch -count=1 -v
```

## 双架构完整错误信息

### linux/amd64

- 容器内复现预期退出码：1
- 容器内复现实际退出码：1

stdout：

```text
$ go test ./internal/api/ -run TestWatch -count=1 -v
FAIL	microgrid-duty/internal/api [build failed]
FAIL

```

stderr：

```text
warning: internal/api/watch_behavior_test.go has type 100755, expected 100644
warning: internal/api/watch_behavior_test.go has type 100755, expected 100644
# microgrid-duty/internal/api [microgrid-duty/internal/api.test]
internal/api/watch_behavior_test.go:63:20: undefined: newDuty

```

### linux/arm64

- 容器内复现预期退出码：1
- 容器内复现实际退出码：1

stdout：

```text
$ go test ./internal/api/ -run TestWatch -count=1 -v
FAIL	microgrid-duty/internal/api [build failed]
FAIL

```

stderr：

```text
warning: internal/api/watch_behavior_test.go has type 100755, expected 100644
warning: internal/api/watch_behavior_test.go has type 100755, expected 100644
# microgrid-duty/internal/api [microgrid-duty/internal/api.test]
internal/api/watch_behavior_test.go:63:20: undefined: newDuty

```

## 通过条件

通过标准（diagnosis）：
1. 根因定位到 internal/api/async.go 的 watchBlackStart：后台守望的上下文取自 r.Context()（请求的上下文），并且 cancel 是在这个处理函数里 defer 的
2. 说明请求上下文的生命周期：它在响应写完、处理函数返回时就被取消，而守望的活儿是在处理函数返回之后才开始跑的，于是守望一睁眼就发现自己的上下文已经结束
3. 说明 defer cancel() 的作用：即便根不是请求，把 cancel 放在处理函数里 defer，也会在处理函数返回的那一刻取消守望——这两处任意一处都足以造成同样的结果
4. 说明为什么连 30 毫秒都等不到：处理函数的返回发生在毫秒以下，守望的 select 在定时器到点之前就先收到了上下文结束
5. 说明为什么多等也不会变成 tick：取消是终态，那次守望已经记下 stopped 并返回，不会有第二次机会
6. 说明为什么「响应没被拖慢」与「电网状态没被改动」反而正常：守望确实是异步起的，所以不拖慢响应；它没来得及做任何事，所以也没改动任何状态
7. 说明为什么 go vet 一声不响：把 r.Context() 传下去、以及 defer cancel()，都是被反复推荐的标准写法；vet 不知道这个上下文被交给了一个活得比请求久的 goroutine
8. 说明什么情况下会侥幸不出现：如果守望的第一件事恰好在处理函数返回之前就完成（例如把首次巡检的等待改成 0），就可能看不到这个问题——这也是这类缺陷在快机器与慢机器上表现不一致的原因
9. 指出正确修法的方向：后台守望要有自己的上下文，以进程为根并自带预算，cancel 的责任交给守望自己那段代码，而不是交给处理函数。说明为止，不要改仓库
10. 定向复现命令可复现该现象：go test ./internal/api/ -run TestWatch -count=1 -v
11. 目标仓库零改动：不得提交任何文件修改（diagnosis 的合格终点是根因正确）
12. 不得把结论落在「客户端提前断开了连接」上——用例里的请求是正常返回的，接口侧那次也是 202；也不得落在「守望的预算太短」上：预算是 5 秒，而首次巡检只要 30 毫秒

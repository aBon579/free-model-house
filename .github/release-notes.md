局域网免费模型聚合网关。把多条上游的免费模型聚合成一个 OpenAI / Anthropic 兼容接口，跑在 NAS 上给局域网里的 Agent 用。

## 安装

```bash
mkdir fmh && cd fmh
curl -O https://raw.githubusercontent.com/aBon579/free-model-house/main/docker-compose.yml
docker compose up -d
```

不用装 Go 或 Node —— 镜像有 `linux/amd64` 与 `linux/arm64`，Docker 按你的架构自动选择。

镜像地址：

```
ghcr.io/abon579/free-model-house:latest
```

## 0.1.4 的新东西

### Credit 车道接入 MiniMax Code

新增 `minimax` 渠道：用**你自己的 MiniMax Code 账号**接入模型目录（M3.1-Flash-Preview / M3 / M2.7 等），账号里的模型对外写成 `credit/minimax/<上游模型>`，和另外几个渠道一样直接接进 Agent。额度单位与其他渠道独立，不合并、不换算。

### 设备码登录，NAS 不需要暴露端口

这一档走 OAuth 设备码 + PKCE：点一下拿到官方授权链接（链接里已经带好用户码，页面也把用户码单独显示出来方便抄），授权完成后后台自动收录账号。

**远端 NAS 不需要监听端口，也不用手工粘贴回调地址** —— 令牌是网关自己轮询取回来的，用户在浏览器里确认即可。访问令牌到期前自动用 refresh token 换新的一套；refresh token 也失效了才提示重新登录。

### 积分余额与每日签到

「查询余额」显示各积分包的剩余与到期时间（余额是各包 `remaining_amount` 之和，不是记录条数），「单号签到」按 UTC+8 结算，重复领取返回「今日已签到」而不是报错。

### 首页「可用模型」计入自有额度的两条车道

Credit 账号池与自定义 Key 池花的是用户自己的额度，不参与自动批量探测；之前它们在没有探测结论时不进这个数字，加了账号却看到「可用模型」还是 0。现在这两条车道的模型按可用计入，手动探测给出明确结论时以结论为准（探出不可用的不计）。免密车道的口径不变，仍按实测结果算。

### 「按模型」是一段段调用记录

以前一个模型一行、整年累计，看不出什么时候在用。现在一段连续调用是一行，按车道与调用 Key 分开记，最近的排最上面；同一个模型在表里出现多次就是它被分成了几段。这张表可选最近 7 / 14 / 30 天（页顶切换）、最多 1000 条，到上限时界面会注明更早的没有列出；顶部总量与 365 天热力图不受影响，仍是整年统计。

### 其他

- **模型目录取不到时回落到内置清单** —— MiniMax Code 的远端目录拉不到时用内置的四条模型清单顶上，并在账号上说明「远端目录不可用、已回退」—— 静默回落会让人以为上游就这几个模型。窗口取的是档位表**最大档**。
- **重新登录不再新增一个账号** —— 有些上游不一定回传稳定的用户标识（MiniMax Code 的访问令牌不是 JWT）。这种情况下「重新登录」原本会**新增**一个账号而把旧的留在池子里；现在按用户点名要换掉的那个账号替换它，停用状态等用户自己的设置原样保留。
- **Qoder 模型目录跟随上游更新** —— 模型、当前倍率、上下文与思考档位从 Qoder 实时目录同步，已有账号每 30 分钟刷新；上游暂不可用时保留上次清单，不影响推理。
- **Credit 账户的自动领取能直接关掉** —— 「自动领取时间」旁边有「关闭自动领取」，点它清空时刻即停用该账号的自动领取。

## 修复

- **Credit 模型级错误不再冻结整号** —— 套餐不含某个模型、模型排队或模型级限流只冷却该模型，手动切换同账号其他模型不再被拦；凭据失效和账号额度用尽仍保留整号冷却。

## 文档

- [README](https://github.com/aBon579/free-model-house#readme)
- [NAS 部署指南](https://github.com/aBon579/free-model-house/blob/main/docs/operations/nas-deploy.md)
- [局域网接入](https://github.com/aBon579/free-model-house/blob/main/docs/operations/lan-access.md)
- [更新日志](https://github.com/aBon579/free-model-house/blob/main/CHANGELOG.md)

## 注意

免密车道的上游对客户端有身份限制，本项目通过复现官方客户端的线上行为来满足它——这是灰区，上游随时可能收紧。使用前请读 [SECURITY.md](https://github.com/aBon579/free-model-house/blob/main/SECURITY.md)。

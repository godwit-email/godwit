---
status: proposed
---

# 只读 CalDAV 日历：复用账户登录，本地缓存一年多的日程实例

用户想在邮件旁边看日历，界面像 Google 日历；日历本来就在 iCloud、Fastmail、Google 这些已经接入邮件的服务上。照 [0040](0040-readonly-carddav-address-books.md) 的通讯录做法，Godwit 接入标准 CalDAV（RFC 4791）作为**只读**数据源：读日程、展开重复规则、缓存到本地 SQLite，给日历页、下一个会议和事件详情用。Godwit 不新建、不修改日程，也不回复邀请。

## 决定

**只读，从不写回。** `internal/caldav` 只发 PROPFIND 和 REPORT（`calendar-query`、`calendar-multiget`、`sync-collection`），没有 PUT、DELETE、PROPPATCH、MKCALENDAR，也不发 iTIP 回复邮件。用户自己的出席状态（PARTSTAT）只显示。测试里的假服务器统计写请求，断言为零。

**两种入口，和通讯录一样。** iCloud、Fastmail 的邮件**账户**页里打开「同步 {服务} 日历」开关，用这个账户钥匙串里的应用专用密码；Gmail 账户另走一次浏览器授权（`ProviderGoogleCalDAV`，先试账户自己的 OAuth 客户端，没有时用公共客户端；Google 的 CalDAV 只认完整的 `https://www.googleapis.com/auth/calendar` 权限，没有只读的 CalDAV 权限）。这样的**日历来源**属于该账户（`calendar_sources.account_id`），随账户删除。没有邮箱的服务（iCloud、Fastmail、Google 或任意 CalDAV 服务器）在「添加账户」里作为「CalDAV 日历」一项接入，排在设置的账户列表里（`AccountEntry.CalendarSource`），可以拖动排序、改名和删除。

**CalDAV 与 iCalendar 自己实现，不加依赖。** 只取读日历需要的部分：发现（`/.well-known/caldav`、principal、`calendar-home-set`；Google 先试 `/caldav/v2/<用户>/user`）、日历列表（名称、颜色、顺序、权限、`getctag`、`sync-token`、组件集，只有 VTODO 的集合不列出）、RFC 5545 的内容行与组件、VTIMEZONE 与 TZID（IANA 名、带厂商前缀的名字、Windows 时区名）、RRULE（含 BYDAY 序数、BYSETPOS、COUNT、UNTIL）、RDATE、EXDATE 和 RECURRENCE-ID 覆盖。重复按墙上时间展开，跨夏令时仍是 09:00。解析器限制单行长度和组件数，坏的或恶意的服务器撑不爆内存。

**本地缓存展开后的实例。** 四张表：`calendar_sources` → `calendars` → `calendar_objects`（每个 href 一份原始 iCalendar 和 etag）→ `calendar_events`（窗口内每个实例一行，按 `(calendar_id, start)` 建索引）。**同步窗口**是 UTC 日期往前两个月、往后一年，每天前移一次，前移后整段重新查询。实例 ID 由 `UNIQUE(object_id, uid, rkey)` 保持稳定，日历页重读不会换 ID；被取消的实例和整个被取消的日程不入库。详情（描述、参会人与回复状态、组织者、会议链接、电话拨入、重复规则）不单独存列，打开时从原始对象重新解析，只展开那一个实例。重复规则的人话（「每周二、周三、周四」「每月第二个周二」）由 `calfmt.Recurrence` 按界面语言生成。

**同步：每 15 分钟，没变就不取。** 后台每 `CalendarSyncInterval`（15 分钟）一轮，每个来源限时 5 分钟；服务器给的 ctag 和 sync-token 都没变、窗口没动、上次没出错的日历整个跳过。变了就用 `sync-collection` 取增量（答 507 截断时接着取下一段），再用 `calendar-multiget` 取改过的对象；没有旧令牌、窗口刚前移、上次出错，或者令牌失效、服务器不支持时，按时间范围整段 `calendar-query`，展开都在本地做。日历列表被截断或为空时不删任何日历。单个日历的 403 只标这个日历（`forbidden`），来源仍算正常；凭据被拒的来源停在「需要更新凭据」，后台不再试，直到用户重新验证。其余失败按 15 分钟 · 2^(n-1) 退避，最长 4 小时，只在内存里。设置里的「立即同步」、「全部立即同步」、日历页的刷新和刚打开开关时立即同步，不受退避限制。改动发 `events.CalendarsChanged`，变更日志里是 `Delta.Calendars` 加 `AllAccounts`（独立的日历账户在账户列表里）。

**哪些日历算「我的」。** Google 的日历 ID 等于用户地址的是主日历；`@group.calendar.google.com` 是用户建的；`@group.v.calendar.google.com` 是只读的订阅（节假日；生日 `#contacts@` 算用户的）；`@import.calendar.google.com` 和别人的地址是别人共享来的。其他服务看日历是否别人共享或代理来的。排序：主日历、我的、服务器顺序、名称。默认全部显示，用户可在设置里逐个隐藏，隐藏只影响显示，仍照常同步。

**外发审计。** 会马上连服务器的本机 API 调用（`AddCalendarSource`、`UpdateCalendarSourceAuth`、`SyncCalendars`）在请求前写一行带主机名的审计记录（ADR 0003），写不进去就不发请求；`SyncCalendars(0)` 记下所有不在等待重新验证的来源。显示、隐藏、改名和读取日程不连网，不记录。`mcp` 角色没有任何日历方法，Wit 也暂不提供日历工具。

## 后果

- Google 的 CalDAV 只提供用户在 <https://calendar.google.com/calendar/syncselect> 勾选的日历，别人共享来的日历要先在那里勾上；设置里给出这个链接。Google Tasks 不走 CalDAV，「Tasks」列不出来。
- 真实的 Google、iCloud、Fastmail 服务器没有在测试中验证：发现路径、ctag 与 sync-token 的行为、507 截断，以及 Google 是否通过 CalDAV 提供生日和节假日日历，都只按文档和假服务器实现。
- 只读意味着邀请仍要在网页或手机上回复；以后要写回，需要另立 ADR（权限、冲突、审计都会不同）。

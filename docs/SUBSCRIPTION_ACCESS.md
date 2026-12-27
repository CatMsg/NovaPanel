# 订阅客户端

普通订阅在「用户管理 → 更多操作 → 订阅客户端」查看。主控聚合订阅在「设置 → 订阅设置 → 订阅客户端」查看。只记录本机成功返回非空配置的 GET 请求。用户中心、HEAD 和失败请求不计。数据库繁忙时可能漏记。

## 数据含义

- 软件和系统取自请求的 User-Agent。用户代理可能被改写，也可能仅报告外层应用的信息。相同软件会合并，变化标记比较同一入口、同一软件相邻两次已知的值。不能据此确定物理设备数量。
- 普通账号显示本机活跃连接快照和账号累计流量，涵盖该账号的所有设备。点击刷新获取当前值。聚合入口仅有共享统计，不尝试用相同 IP 猜测用户。
- 来源默认为直接连接地址。只有直接对端处于内置 Cloudflare 网段时，才解析单个有效的 CF-Connecting-IP。经本机反代或 Tunnel 转发时可能只能看到代理地址。仅用于展示，不参与认证。网段来源为 https://www.cloudflare.com/ips-v4/ 和 https://www.cloudflare.com/ips-v6/ 。
- 明细滚动保留 30 天，每页 50 条。启动时和每小时清理过期条目，并清空过期汇总的 IP 和版本。首次、最近时间与累计次数继续保留。删除用户时同步清除对应记录。历史备份可能仍有旧记录，请妥善保管。仅已登录的面板管理接口可查询。
- 不保存完整 User-Agent、订阅 URL 或额外标识。上线前的拉取无法回溯。

## 自动查询（默认）

打开订阅客户端或翻页时，面板优先读取本地 MMDB 与可信 Cloudflare 连接携带的 CF-IPCountry。国家、城市、ASN、网络名称不完整时，服务端将对应的公网 IP 发往 [ipwho.is](https://ipwhois.io/documentation) 补查，不转发原始请求头、订阅链接或账号。仅处理本页订阅明细和软件汇总中的地址，不查询实时代理连接。归属地是估计值，可能随数据库更新变化。

成功结果在本机缓存 30 天，失败短暂缓存 5 分钟。单页在线补查限时约 2.2 秒，超时或达到服务商限制时保留已有信息。订阅拉取本身不触发在线查询。缓存仅以 IP 的摘要为键，不关联账号，在账号删除后仍可复用至过期。

若不允许外发地址，在面板服务环境中设置 `NOVAS_GEOIP_MODE=offline` 并重启。此模式只使用本地库和可信 Cloudflare 国家信息，不读取在线缓存。

## 可选离线地理信息

更新服务端后，在提供订阅的服务器执行以下命令。自定义数据库目录时，使用与服务相同的 NOVAS_DB_FOLDER。

```sh
/usr/local/novas/novas geoip-update
```

该命令下载当月的 DB-IP Lite City 和 ASN 文件，当月文件尚未发布时尝试上月。检查 MMDB 类型后逐个替换，重新打开详情即可生效。以后可按月手动重复执行。离线库不自动下载。未安装库也可使用默认自动模式。

也可将已有的 GeoLite2-City.mmdb 和 GeoLite2-ASN.mmdb 放到数据库目录内的 geoip 子目录，优先于 DB-IP。地理位置仅供参考。网络名称优先采用 ISP 字段，缺失时采用 ASN 所属组织。

IP Geolocation by [DB-IP](https://db-ip.com/). [City Lite](https://db-ip.com/db/download/ip-to-city-lite) and [ASN Lite](https://db-ip.com/db/download/ip-to-asn-lite) are optional downloads, licensed under [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/).

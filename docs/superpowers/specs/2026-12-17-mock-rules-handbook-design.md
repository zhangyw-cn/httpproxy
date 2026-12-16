# Mock 规则语法手册设计

**日期：** 2026-12-17  
**状态：** 待审阅  
**范围：** 写一份给 `.mock` 文件作者看的中文语法手册，在 README 里加一句链接，并用测试锁住手册里的规则示例。手册描述当前实现，不改规则语言。

## 1. 目标

正在写 `.httpproxy/mocks/*.mock` 的人，不看解析器、不看产品规格，也能写出合法规则，并且能从手册末尾抄出常见场景。

交付三处改动：

1. 新建 `docs/mock-rules.md`。全文中文。`rule`、`return`、`if`、`forward` 这些关键字保持英文原文。
2. 在 `README.md` 的 `## Mock profiles` 一节末尾加这一句：

   `The full syntax and common examples are in [docs/mock-rules.md](docs/mock-rules.md) (Chinese).`

3. 增加第 6 节的 Go 测试。

`docs/superpowers/specs/2026-12-14-mock-rules-design.md` 保持不动。手册内容以当前 `internal/mock` 和代理里的 Mock 行为为准。

## 2. 非目标

- 不写 Mock 页怎么新建、启用、保存，不写配置名规则。
- 不写 HTTP API。
- 不写抓包记录里的 `mock_rule`、`mock_profile`、`mock_upstream`。
- 不写 WebSocket、hosts、抓包策略的完整说明。WebSocket 只在「命中之后」留一句。
- 不另做一份错误大全。保存失败的原因写在对应章节里。
- 不改规则语言，不改 README 里已有的 `GET .../health` 示例。
- 手册里不放会解析失败的代码块。错误用法用散文写出原因。

## 3. 手册结构

`docs/mock-rules.md` 的一级标题是「Mock 规则」。下面这些二级标题顺序固定。开头用一段话说这份文件描述 `.mock` 规则语言。

1. 文件
2. 一条规则
3. 匹配
4. 分支
5. 指令
6. 条件和变量
7. JSON 正文
8. 注释和字符串
9. 命中之后
10. 场景示例

围栏代码块只用 `nginx`。每个围栏去掉首尾空白后必须以 `rule` 开头，并且是当前解析器能接受的完整配置。指令片段用行内代码，不单独占一个围栏。手册正文互相引用时用上面的二级标题，不使用本规格的章节号。「一条规则」里的围栏与第 5 节的健康检查规则相同。

## 4. 各章必须写明的规则

### 4.1 文件

文件在 `.httpproxy/mocks/` 下，后缀是 `.mock`，必须是 UTF-8。一个文件最多 100 条 `rule`，最大 1 MiB。空文件等于没有规则。

能定位到某一行的保存错误以「第 12 行：」这种前缀开头，行号从 1 计。手册在各章引用原因时只写前缀后面的那句。整份文件被拒绝时不带行号，原因是「配置文件必须是 UTF-8」「配置文件不能超过 1 MiB」「规则超过 100 条」。

### 4.2 一条规则

用第 5 节的健康检查规则说明骨架：`rule 方法 主机/路径 { ... }`。指令以分号结尾。`rule`、`if`、`else`、`return`、`request`、`response` 这些块的右括号后面不加分号。一个 `rule` 里要么直接写一个动作，要么写 `if` 链。

### 4.3 匹配

- `rule` 后面是 `方法 主机/路径`。方法是只含字母的词，或者 `*`。比较时忽略大小写。`*` 匹配任意方法。方法不合法时保存失败，原因是「方法不合法」。
- 主机可以是域名、`*.example.com`、带端口的主机，或 IP。IPv6 写成 `[::1]` 这种括号形式。主机比较忽略大小写。主机不合法时保存失败，原因是「主机不合法」。
- 不写端口时，匹配 80、443，以及请求里没有端口的主机。写了端口只匹配这个端口。
- `*.example.com` 匹配它的子域，包括多级子域，例如 `a.b.example.com`。它不匹配 `example.com` 本身。
- 路径从 `/` 开始，按 `/` 分段，区分大小写。`/v1/users` 和 `/v1/users/` 是两条不同的路径。路径缺 `/` 时保存失败，原因是「路径必须以 / 开头」。匹配路径里写出 `?` 时保存失败，原因是「查询串不参与匹配」。
- `:name` 只匹配一段非空路径。`name` 由字母、数字和 `_` 组成。名字不合法时保存失败，原因是「路径参数不合法」。同一条匹配里同一个名字出现两次，保存失败，原因是「路径参数重复」。
- `*` 只能作为最后一段。它表示这一段以及后面的任意内容，可以是空，所以 `api.example.com/v1/*` 能匹配 `/v1`、`/v1/` 和 `/v1/a/b`。`*` 不产生变量。写在中间时保存失败，原因是「* 只能放在路径末尾」。
- 按文件顺序，第一条方法、主机和路径都匹配的 `rule` 生效。更具体的路径写在前面。一条都不匹配就原样转发。

### 4.4 分支

- 没有 `if` 时，`rule` 里只有一个动作。有 `if` 时写成 `if`、若干 `else if`、可选的 `else`。`else` 最多一条，并且放在最后。已经写过 `else` 再写 `else` 时保存失败，原因是「else 必须在最后」。`if` 的分支里再写 `if` 时保存失败，原因是「if 不能嵌套」。`if` 不能和动作写在同一个块里，原因是「if 不能和动作写在一起」。
- 一个分支只有一个动作。`return { ... }` 直接返回，不连接上游。另一边是 `request`、`forward;`、`response`：先改请求，再转发，再改上游响应。`request` 和 `response` 可以不写；写了其中任何一个，就必须有且只有一条 `forward;`。文件里这三行的先后不影响执行顺序。
- `return` 和 `forward` 写在一起时保存失败，原因是「return 和 forward 不能同时出现」。`request`、`response`、`forward` 各重复一次时，原因分别是「request 重复」「response 重复」「forward 重复」。一个分支里两种动作都没有，原因是「缺少 return 或 forward」。写了 `request` 或 `response` 却没有 `forward;`，原因是「必须有 forward」。
- 条件从上到下，第一条成立的分支生效。可以不写 `else`。条件都不成立时，这条规则改为原样转发，后面的 `rule` 不再尝试。
- `response` 里也可以写 `if` / `else if` / `else`，每个分支里只写 `status`、`header`、`body`。这些条件看到的是上游的原始状态码和正文。`response` 里要么只写直接改动，要么只写 `if` 分支。混写时保存失败，原因是「response 里不能同时写直接改动和 if」。同一个 `response` 里再写第二条 `if`，原因是「response 里不能再写 if」。`response` 的分支里再写 `if`，原因是「if 不能嵌套」。条件都不成立、又没有不带条件的改动时，响应保持上游原样。
- 空的 `request { }` 或 `response { }` 等于没写。`return` 省略 `status` 时是 200，省略 `body` 时正文为空。`response` 里没写的状态码、头和正文保持上游的值。

### 4.5 指令

- 每条指令以分号结尾。`status`、`body`、`method`、`path` 在同一个块里各写一次。`header` 可以写多条，同名头（忽略大小写）保留最后一条。重复时保存失败，原因是「这条指令重复了」。放错位置时，原因是「这条指令不能写在这里」。
- `status 200;` 只放在 `return` 和 `response`。必须是 100 到 599 的整数，中间不能有变量。写错时保存失败，原因是「状态码必须是 100 到 599 的整数」。
- `header Name value;` 可以放在 `request`、`return`、`response`。名字和值都要写。名字不合法时保存失败，原因是「头名称不合法」。值为 `""` 时，从将要发出的请求或上游响应里去掉这个头。`return` 里没写的头不会出现；在 `return` 里把值写成 `""` 时，这个头也不会出现。
- `body` 设置正文。引号或反引号开头是原始文本，不自动加 `Content-Type`。紧接着 `{` 或 `[` 时是 JSON，写在「JSON 正文」。
- `method` 和 `path` 只放在 `request`。`method` 替换之后必须是只含字母的非空词，按写下来的大小写发出。`path` 可以带 `?` 查询串，替换之后必须以 `/` 开头。值里没有 `$` 时，保存阶段就检查：方法不合法的原因是「方法不合法」，路径不以 `/` 开头的原因是「路径必须以 / 开头」。值里有 `$` 时，替换后再检查，不满足则执行失败，原因写在「命中之后」。

### 4.6 条件和变量

- `if` 的括号里是 `左边 比较符 右边`，比较符两边留空格，否则保存失败，原因是「比较符两边要留空格」。比较符是 `=`、`!=`、`contains`、`>`、`>=`、`<`、`<=`。其他比较符保存失败，原因是「比较符不合法」。多个条件用 `and` 连起来，没有 `or`。
- `=`、`!=`、`contains` 按文本比较，`contains` 区分大小写。`>` 这一组在替换之后两边都要是整数（可以有负号，不能有小数），否则执行失败，原因写在「命中之后」。
- 左边和右边可以是 `$变量`、整数、双引号字符串、反引号字符串，或不含空格的一段文字。
- 变量没有对应值时换成空。同一个查询参数出现多次时取第一个。同名请求头出现多次时取第一个，请求头名字不区分大小写。`$$` 表示一个 `$`。`$` 后面不是合法变量时保存失败，原因是「变量不合法」。
- `$id` 是路径里的 `:id`。`$query.q` 的参数名是第一个 `.` 之后的全部文字。`$header.Accept` 同样。`$body` 是请求正文。`$method`、`$path`、`$host` 是客户端原始方法、路径和主机名。`$path` 含查询串。`$host` 不含端口。
- `$status` 和 `$resp` 是上游状态码和正文，只能写在 `response` 里，包括 `response` 里的 `if`。写在别处保存失败，原因是「$status 只能写在 response 里」或「$resp 只能写在 response 里」。
- `$method`、`$path`、`$host`、`$body`、`$header` 和路径参数看的是客户端原始请求，不是 `request` 块改过之后的值。在 `response` 里，`$header` 仍然读客户端请求。
- 请求里的查询串不是合法的百分号编码时，读取 `$query.` 会执行失败。正文按 UTF-8 解释，不是合法 UTF-8 时执行失败。原因写在「命中之后」。

### 4.7 JSON 正文

- `body` 后面紧接着 `{` 或 `[` 时按 JSON 解析。`body json` 后面也必须是 `{` 或 `[`，和省略 `json` 的含义相同。
- 这里的括号是 JSON，不是配置块，结束括号后面写分号。内容必须是对象或数组，可以嵌套。键用双引号，不支持尾逗号，JSON 里面没有注释。写错时保存失败，原因是「JSON 无效」。
- 只在 JSON 字符串里替换 `$变量`，对象键和字符串值都可以。数字、布尔值、`null` 里写不出 `$`，这种文本保存失败，原因是「JSON 无效」。`$$` 在字符串里表示一个 `$`。替换进去的文本按 JSON 转义：引号、反斜杠和控制字符会转义，`&`、`<`、`>` 保持原样。
- 发给对端时重新编码成一行 JSON，对象键的顺序与文件中一致。
- 这个块里没有写过 `header Content-Type ...` 时，自动加上 `Content-Type: application/json`。写过就不自动加，包括 `header Content-Type "";`。是否写过与这几条指令的先后无关。原始文本的 `body` 不自动加这个头。

### 4.8 注释和字符串

- `#` 到行尾是注释。字符串里的 `#` 仍是正文。
- 双引号字符串不能跨行。转义只有 `\\`、`\"`、`\n`。其他转义保存失败，原因是「字符串转义无效」。没结束时原因是「字符串没有结束」。
- 反引号字符串可以跨行，中间按原样保留，不能再包含反引号，没有 `\\`、`\n` 这种转义。
- 两种字符串里都识别 `$$`。
- 不加引号的值写到空白、分号或 `#` 为止，去掉首尾空白。值里有空格或 `#` 时用引号或反引号。

### 4.9 命中之后

这一章只写下面这些结果。

- 按文件顺序，第一条方法、主机和路径都匹配的 `rule` 生效。它的条件都不成立、又没有 `else` 时，请求原样转发，后面的 `rule` 不再尝试。一条规则都没匹配上，同样原样转发。
- `return` 把状态码、头和正文写给客户端，不连接上游。客户端只看到规则写出的头、自动加上的 `Content-Type`（如果有）和重新计算的 `Content-Length`。
- `forward` 先应用 `request`，再按原来的主机名拨号，上游响应回来后应用 `response`。规则不改主机名、`Host` 头和 TLS 服务器名。拨号地址仍由 hosts 配置决定。
- 变量在改请求之前取客户端原始请求。这里只留一句，完整列表在「条件和变量」。
- 命中规则后，请求正文先读完，上限 1048576 字节。超过上限时执行失败，不转发截断后的正文。`response` 要用 `$resp` 或替换正文时，上游正文也是这个上限。只改状态码或响应头时，响应正文仍按原样流转。响应正文超过上限时，上游已经收到请求。
- 规则替换正文时，代理重新计算 `Content-Length`。JSON 正文发出去的是一行。
- 执行失败时，客户端收到 502，正文是一行 `mock rule failed: ...`，以换行结束。原因只有这些：`body exceeds 1048576 bytes`、`invalid UTF-8`、`comparison is not an integer`、`method is invalid`、`path must start with /`、`path is invalid`、`query is invalid`。`path is invalid` 表示替换后的路径无法写成请求行，这次请求不会发出。`query is invalid` 表示规则读到的查询串不是合法的百分号编码。上游自己连接失败时，仍是代理原来的 502，正文不是这句 `mock rule failed`。
- 当前启用的配置里，只要有一条规则的主机能匹配这个 HTTPS 主机，这条连接就会解密，这些主机需要信任本地 CA。解密之后方法和路径都没有命中时，请求仍转发到上游。抓包和 Mock 都不需要解密时，连接仍是隧道，规则看不到里面的请求。
- WebSocket 握手和帧不进入 Mock，仍按原来的路径转发。

## 5. 场景示例

「场景示例」一章先说明：每一段都是独立的完整 `rule`，可以直接贴进 `.mock` 文件。放进同一个文件时，更具体的路径写在前面，末尾带 `*` 的那条放在最后。同一条路径只保留先写到的那条规则。

每段前面用一两句说明什么时候用，然后放上下面的规则。正文与这里保持一致。

固定文本，健康检查：

```nginx
rule GET api.example.com/health {
    return {
        status 200;
        body "ok";
    }
}
```

固定 JSON。不写 `Content-Type` 时自动加上 `application/json`：

```nginx
rule GET api.example.com/v1/users {
    return {
        status 200;
        body {
            "users": [
                {"id": "1", "name": "Ada"}
            ]
        };
    }
}
```

路径参数回填：

```nginx
rule GET api.example.com/v1/users/:id {
    return {
        status 200;
        body {
            "id": "$id",
            "name": "Ada"
        };
    }
}
```

按查询参数分支。`$query.admin` 没有值时是空，走 `else`：

```nginx
rule GET api.example.com/v1/session {
    if ($query.admin = 1) {
        return {
            status 200;
            body { "role": "admin" };
        }
    }
    else {
        return {
            status 200;
            body { "role": "user" };
        }
    }
}
```

没有认证头时返回 401。缺这个头时 `$header.Authorization` 是空：

```nginx
rule GET api.example.com/v1/me {
    if ($header.Authorization = "") {
        return {
            status 401;
            body { "error": "unauthorized" };
        }
    }
    else {
        return {
            status 200;
            body { "name": "Ada" };
        }
    }
}
```

末尾 `*` 兜底。它也匹配 `/v1` 和 `/v1/`，所以要写在更具体的规则后面：

```nginx
rule GET api.example.com/v1/* {
    return {
        status 404;
        body {
            "error": "not found",
            "path": "$path"
        };
    }
}
```

给转发请求加一个头，其余原样转发：

```nginx
rule POST api.example.com/v1/orders {
    request {
        header X-Debug 1;
    }
    forward;
}
```

改方法和路径再转发。`path` 可以带查询串：

```nginx
rule POST api.example.com/v1/legacy/orders {
    request {
        method PUT;
        path /v1/orders?from=legacy;
    }
    forward;
}
```

上游状态码大于等于 500 时，换成 200 和一份 JSON。小于 500 时响应保持上游原样：

```nginx
rule POST api.example.com/v1/orders {
    forward;
    response {
        if ($status >= 500) {
            status 200;
            body { "error": "mock" };
        }
    }
}
```

去掉请求里的 `Cookie`，同时去掉上游响应里的 `Set-Cookie`：

```nginx
rule GET api.example.com/v1/profile {
    request {
        header Cookie "";
    }
    forward;
    response {
        header Set-Cookie "";
    }
}
```

多行原始正文。反引号里的换行会原样保留，并自己写上 `Content-Type`：

```nginx
rule POST api.example.com/v1/echo {
    return {
        status 200;
        header Content-Type text/plain;
        body `
line1
line2
`;
    }
}
```

## 6. 验收

手册写完后，用一个 Go 测试读 `docs/mock-rules.md`，抽出每个 `nginx` 围栏。围栏去掉首尾空白后必须以 `rule` 开头，并且 `internal/mock.Parse` 成功。测试不另抄一份示例。README 的 Mock 一节包含第 1 节那句英文链接。产品规格文件没有被修改。

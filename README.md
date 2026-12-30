# go-lua-ds

这是一个使用纯 Go 实现的 Lua 5.5.1 解释器：不依赖第三方库、不使用 cgo，也不使用代码生成。

## 构建

```bash
go build -o go-lua .
```

## 运行完整用户模式测试

```bash
cd lua/testes
../../go-lua -e '_U=true' all.lua
```

测试成功时最后会输出：

```text
final OK !!!
```

`lua/` 目录包含官方 Lua 5.5.1 参考源码及测试套件，作为兼容性参考和验证用例。

## 目录结构

- `main.go`: 命令行入口
- `vm/`: 词法、语法、编译器、VM、GC、协程和标准库实现
- `lua/`: Lua 5.5.1 官方参考源码与测试

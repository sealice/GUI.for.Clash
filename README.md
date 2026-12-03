本分支修改主要是将托盘、核心服务与 GUI 拆分为常驻 Tray Host 和按需启动的 GUI 进程。关闭窗口可以选择退出界面（GUI）进程来释放内存，以达到减少内存占用的目的。同时提供了更多的托盘操作项。

> 警告：退出界面（GUI）进程后计划任务和插件不能在后台继续运行，有需要这两方面需求的请慎重选择！（可以看分支[feat/tray_expand](https://github.com/sealice/GUI.for.Clash/tree/feat/tray_expand)，这个只提供了更多的托盘操作项）

## Preview

Take a look at the live version here: 👉 <a href="https://gui-for-cores.github.io/guide/gfc/" target="_blank">Live Demo</a>

<div align="center">
  <img src="docs/imgs/light.png">
</div>

## Document

[how-to-use](https://gui-for-cores.github.io/guide/gfc/how-to-use)

## Build

1、Build Environment

- Node.js [link](https://nodejs.org/en)

- pnpm ：`npm i -g pnpm`

- Go [link](https://go.dev/)

- Wails [link](https://wails.io/) ：`go install github.com/wailsapp/wails/v2/cmd/wails@latest`

2、Pull and Build

```bash
git clone https://github.com/GUI-for-Cores/GUI.for.Clash.git

cd GUI.for.Clash/frontend

pnpm install --frozen-lockfile && pnpm build

cd ..

wails build
```

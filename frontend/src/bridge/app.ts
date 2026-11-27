import * as Bridge from '@wails/go/bridge/App'
import {
  IsNotificationAvailable,
  RequestNotificationAuthorization,
  SendNotification,
} from '@wails/runtime/runtime'

import { sampleID } from '@/utils'

export const RestartApp = async (admin: boolean) => {
  const { flag, data } = await Bridge.RestartApp(admin)
  if (!flag) {
    throw data
  }
}

export const ExitApp = Bridge.ExitApp

export const RequestTrayHostExit = async () => {
  const { flag, data } = await Bridge.RequestTrayHostExit()
  if (!flag) {
    throw data
  }
}

export const GetTrayGUIExitDelay = async () => {
  const { flag, data } = await Bridge.GetTrayGUIExitDelay()
  if (!flag) {
    throw data
  }
  return parseGUIExitDelay(data)
}

export const SetTrayGUIExitDelay = async (delay: App.GUIExitDelay) => {
  const { flag, data } = await Bridge.SetTrayGUIExitDelay(delay)
  if (!flag) {
    throw data
  }
  return parseGUIExitDelay(data)
}

export const RequestGUIWindowClose = async () => {
  const { flag, data } = await Bridge.RequestGUIWindowClose()
  if (!flag) {
    throw data
  }
  return parseGUIExitDelay(data)
}

const parseGUIExitDelay = (value: string): App.GUIExitDelay => {
  switch (value) {
    case 'immediate':
    case '1m':
    case '10m':
    case '30m':
    case 'never':
      return value
    default:
      throw new Error(`Unsupported GUI exit delay returned by tray host: ${value}`)
  }
}

export const ShowMainWindow = Bridge.ShowMainWindow

export const UpdateTray = async (tray: App.TrayContent) => {
  const { flag, data } = await Bridge.UpdateTray(tray)
  if (!flag) throw data
}

export const UpdateTrayMenus = async (menus: App.MenuItem[]) => {
  const { flag, data } = await Bridge.UpdateTrayMenus(menus as any)
  if (!flag) throw data
}

export const UpdateTrayAndMenus = async (tray: App.TrayContent, menus: App.MenuItem[]) => {
  const { flag, data } = await Bridge.UpdateTrayAndMenus(tray, menus as any)
  if (!flag) throw data
}

export const GetEnv = <T extends string | undefined = undefined>(
  key?: T,
): Promise<T extends string ? string : App.AppEnv> => {
  return Bridge.GetEnv(key || '')
}

export const IsStartup = Bridge.IsStartup

export const GetSystemProxy = async () => {
  const { flag, data } = await Bridge.GetSystemProxy()
  if (!flag) {
    throw data
  }
  return data
}

export const SetSystemProxy = async (
  enable: boolean,
  server: string,
  proxyType: 'mixed' | 'http' | 'socks' = 'mixed',
  bypass = '',
  services: string[] = [],
) => {
  const { flag, data } = await Bridge.SetSystemProxy(enable, server, proxyType, bypass, services)
  if (!flag) {
    throw data
  }
  return data
}

export const SetSystemDNS = async (servers: string, services: string[] = []) => {
  const { flag, data } = await Bridge.SetSystemDNS(servers, services)
  if (!flag) {
    throw data
  }
  return data
}

export const GetSystemProxyBypass = async () => {
  const { flag, data } = await Bridge.GetSystemProxyBypass()
  if (!flag) {
    throw data
  }
  return data
}

export const GetInterfaces = async () => {
  const { flag, data } = await Bridge.GetInterfaces()
  if (!flag) {
    throw data
  }
  return data.split('|')
}

export const Notify = async (title: string, body: string) => {
  if (!(await IsNotificationAvailable())) {
    throw new Error('Notifications not available on this platform')
  }
  await RequestNotificationAuthorization()
  await SendNotification({ id: sampleID(), title, body })
}

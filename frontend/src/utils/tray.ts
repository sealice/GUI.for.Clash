import {
  EventsEmit,
  Notify,
  RestartApp,
  EventsOn,
  ShowMainWindow,
  UpdateTrayAndMenus,
} from '@/bridge'
import { BuiltInOutbound, ModeOptions } from '@/constant/kernel'
import { OS, Theme } from '@/enums/app'
import { ProxyGroupType } from '@/enums/kernel'
import i18n from '@/lang'
import {
  useAppSettingsStore,
  useKernelApiStore,
  useEnvStore,
  usePluginsStore,
  useAppStore,
  useProfilesStore,
} from '@/stores'
import { eventBus } from './eventBus'
import { message } from './interaction'
import {
  debounce,
  exitApp,
  handleChangeMode,
  handleUseProxy,
  APP_TITLE,
  APP_VERSION,
} from '@/utils'

let menuItemHandlerMap: Recordable<() => unknown> = {}
const pendingMenuActionEvents = new Set<string>()
const trayCoreStateSynchronized = Symbol('trayCoreStateSynchronized')
let queuedMenuActions = 0
let menuActionQueue: Promise<unknown> = Promise.resolve()

const synchronizeTrayActionState = async () => {
  const envStore = useEnvStore()
  if (!envStore.env.trayHostManaged) return
  await useKernelApiStore().syncTrayStateFromHost()
}

const executeMenuAction = (event: string) => {
  const handler = menuItemHandlerMap[event]
  if (!handler) {
    if (pendingMenuActionEvents.size >= 32) {
      pendingMenuActionEvents.delete(pendingMenuActionEvents.values().next().value!)
    }
    pendingMenuActionEvents.add(event)
    return
  }
  queuedMenuActions += 1
  let coreStateSynchronized = false
  menuActionQueue = menuActionQueue
    .then(async () => {
      await synchronizeTrayActionState()
      coreStateSynchronized = (await handler()) === trayCoreStateSynchronized
    })
    .catch(message.error)
    .finally(async () => {
      queuedMenuActions -= 1
      if (useEnvStore().env.trayHostManaged && !coreStateSynchronized) {
        await synchronizeTrayActionState().catch(message.error)
      }
      if (
        queuedMenuActions === 0 &&
        useEnvStore().env.trayHostManaged &&
        useAppStore().isGUIInBackground
      ) {
        try {
          await useAppSettingsStore().flushAppSettings()
        } catch (error) {
          message.error(error)
        }
        if (queuedMenuActions !== 0 || !useAppStore().isGUIInBackground) return
        EventsEmit('onTrayBackgroundMenuActionComplete')
      }
    })
}

EventsOn('onMenuItemClick', executeMenuAction)

const getTrayIcons = () => {
  const envStore = useEnvStore()
  const appSettings = useAppSettingsStore()
  const kernelApiStore = useKernelApiStore()

  const themeMode = appSettings.themeMode
  const ext = envStore.env.os === OS.Linux ? '.png' : '.ico'
  const folder = envStore.env.os === OS.Linux ? 'imgs' : 'icons'
  let icon = `data/.cache/${folder}/tray_normal_${themeMode}${ext}`

  if (kernelApiStore.running) {
    if (kernelApiStore.config.tun.enable) {
      icon = `data/.cache/${folder}/tray_tun_${themeMode}${ext}`
    } else if (envStore.systemProxy) {
      icon = `data/.cache/${folder}/tray_proxy_${themeMode}${ext}`
    }
  }
  return icon
}

const generateUniqueEventsForMenu = (menus: App.MenuItem[]) => {
  const { t } = i18n.global
  const handlers: Recordable<() => unknown> = {}

  let index = 0
  function processMenu(menu: App.MenuItem) {
    const _menu = { ...menu, text: t(menu.text || ''), tooltip: t(menu.tooltip || '') }
    const { event, children } = menu

    if (event) {
      _menu.event = index + '_' + menu.text
      if (typeof event === 'function') handlers[_menu.event] = event
    }

    if (children && children.length > 0) {
      _menu.children = children.map(processMenu)
    }

    index += 1
    return _menu
  }

  const translatedMenus = menus.map(processMenu)
  menuItemHandlerMap = handlers
  for (const event of pendingMenuActionEvents) {
    pendingMenuActionEvents.delete(event)
    if (!handlers[event]) {
      message.error(`The tray action is no longer available: ${event}`)
      continue
    }
    executeMenuAction(event)
  }
  return translatedMenus
}

export const dispatchTrayMenuEvent = (event: string) => executeMenuAction(event)

const getTrayMenus = () => {
  const envStore = useEnvStore()
  const appSettings = useAppSettingsStore()
  const kernelApiStore = useKernelApiStore()
  const pluginsStore = usePluginsStore()
  const profilesStore = useProfilesStore()

  let pluginMenus: App.MenuItem[] = []
  let pluginMenusHidden = !appSettings.app.addPluginToMenu

  let groupMenus: App.MenuItem[] = []
  const groupMenusHidden = !appSettings.app.addGroupToMenu

  const { proxies } = kernelApiStore

  if (!groupMenusHidden) {
    groupMenus = Object.values(proxies)
      .filter((v) => {
        if (v.hidden || v.name === 'GLOBAL') return false
        return [
          ProxyGroupType.Selector,
          ProxyGroupType.UrlTest,
          ProxyGroupType.Fallback,
          ProxyGroupType.LoadBalance,
        ].includes(v.type as ProxyGroupType)
      })
      .sort((a, b) => {
        const aIndex = proxies.GLOBAL?.all.indexOf(a.name) || 0
        const bIndex = proxies.GLOBAL?.all.indexOf(b.name) || 0
        return aIndex - bIndex
      })
      .map((group) => {
        const all = group.all
          .filter((proxy) => {
            const history = proxies[proxy]?.history || []
            const alive = (history[history.length - 1]?.delay || 0) > 0
            return (
              appSettings.app.kernel.unAvailable ||
              BuiltInOutbound.includes(proxy) ||
              proxies[proxy]?.all ||
              alive
            )
          })
          .map((proxy) => {
            const history = proxies[proxy]?.history || []
            const delay = history[history.length - 1]?.delay || 0
            return { ...proxies[proxy], delay }
          })
          .sort((a, b) => {
            if (!appSettings.app.kernel.sortByDelay || a.delay === b.delay) return 0
            if (!a.delay) return 1
            if (!b.delay) return -1
            return a.delay - b.delay
          })
        return { ...group, all }
      })
      .map((group) => {
        return {
          type: 'item',
          text: group.name,
          show: true,
          children: group.all.map((proxy) => {
            return {
              type: 'item',
              text: proxy.name,
              show: true,
              checkable: true,
              checked: proxy.name === group.now,
              event: () => {
                handleUseProxy(group, proxy)
              },
            }
          }),
        }
      })
  }

  if (!pluginMenusHidden) {
    const filtered = pluginsStore.plugins.filter(
      (plugin) => Object.keys(plugin.menus).length && !plugin.disabled,
    )
    pluginMenusHidden = filtered.length === 0
    pluginMenus = filtered.map(({ id, name, menus }) => {
      return {
        type: 'item',
        text: name,
        children: Object.entries(menus).map(([text, event]) => {
          return {
            type: 'item',
            text,
            event: () =>
              pluginsStore.manualTrigger(id, event as any).catch((err: any) => {
                Notify('Error', err.message || err)
              }),
          }
        }),
      }
    })
  }

  const trayMenus: App.MenuItem[] = [
    {
      type: 'item',
      text: 'tray.showMainWindow',
      hidden: envStore.env.os === OS.Windows || envStore.env.trayHostManaged,
      event: ShowMainWindow,
    },
    {
      type: 'separator',
      hidden: envStore.env.os === OS.Windows || envStore.env.trayHostManaged,
    },
    {
      type: 'item',
      text: 'kernel.mode',
      hidden: !kernelApiStore.running,
      children: ModeOptions.map((mode) => ({
        type: 'item',
        text: mode.label,
        checkable: true,
        checked: kernelApiStore.config.mode === mode.value,
        event: () => handleChangeMode(mode.value),
      })),
    },
    {
      type: 'item',
      text: 'tray.proxyGroup',
      hidden: groupMenusHidden || !kernelApiStore.running,
      children: groupMenus,
    },
    {
      type: 'item',
      text: 'tray.kernel',
      children: [
        {
          type: 'item',
          text: 'tray.startKernel',
          hidden: kernelApiStore.running,
          event: kernelApiStore.startCoreFromTray,
        },
        {
          type: 'item',
          text: 'tray.restartKernel',
          hidden: !kernelApiStore.running,
          event: kernelApiStore.restartCoreFromTray,
        },
        {
          type: 'item',
          text: 'tray.stopKernel',
          hidden: !kernelApiStore.running,
          event: kernelApiStore.stopCoreFromTray,
        },
      ],
    },
    {
      type: 'item',
      text: 'tray.switchProfile',
      hidden: profilesStore.profiles.length === 0,
      children: profilesStore.profiles.map((profile) => ({
        type: 'item',
        text: profile.name,
        checkable: true,
        checked: appSettings.app.kernel.profile === profile.id,
        event: async () => {
          if (appSettings.app.kernel.profile === profile.id) return
          if (kernelApiStore.starting || kernelApiStore.stopping || kernelApiStore.restarting) {
            throw 'A core operation is already in progress'
          }
          if (kernelApiStore.running) {
            await kernelApiStore.restartCore(async () => {
              appSettings.app.kernel.profile = profile.id
            })
          } else {
            appSettings.app.kernel.profile = profile.id
          }
          return trayCoreStateSynchronized
        },
      })),
    },
    {
      type: 'separator',
      hidden: !kernelApiStore.running,
    },
    {
      type: 'item',
      text: 'tray.proxy',
      hidden: !kernelApiStore.running,
      children: [
        {
          type: 'item',
          text: 'tray.setSystemProxy',
          hidden: envStore.systemProxy,
          event: envStore.setSystemProxy,
        },
        {
          type: 'item',
          text: 'tray.clearSystemProxy',
          hidden: !envStore.systemProxy,
          event: envStore.clearSystemProxy,
        },
      ],
    },
    {
      type: 'item',
      text: 'tray.tun',
      hidden: !kernelApiStore.running,
      children: [
        {
          type: 'item',
          text: 'tray.enableTunMode',
          hidden: kernelApiStore.config.tun.enable,
          event: () => kernelApiStore.updateConfig({ tun: { enable: true } }),
        },
        {
          type: 'item',
          text: 'tray.disableTunMode',
          hidden: !kernelApiStore.config.tun.enable,
          event: () => kernelApiStore.updateConfig({ tun: { enable: false } }),
        },
      ],
    },
    {
      type: 'item',
      text: 'tray.plugins',
      hidden: pluginMenusHidden,
      children: pluginMenus,
    },
    {
      type: 'separator',
    },
    {
      type: 'item',
      text: 'tray.restart',
      tooltip: 'tray.restartTip',
      hidden: envStore.env.trayHostManaged,
      event: () => RestartApp(envStore.env.isPrivileged),
    },
    {
      type: 'item',
      text: 'tray.exit',
      tooltip: 'tray.exitTip',
      hidden: envStore.env.trayHostManaged,
      event: exitApp,
    },
  ]

  return trayMenus
}

const synchronizeTrayAndMenus = async () => {
  const trayMenus = getTrayMenus()
  const trayIcons = getTrayIcons()
  const envStore = useEnvStore()
  const kernelApiStore = useKernelApiStore()
  const pluginsStore = usePluginsStore()
  const profilesStore = useProfilesStore()

  const isDarwin = envStore.env.os === OS.Darwin
  const title = isDarwin ? '' : APP_TITLE

  const { t } = i18n.global
  const tooltip = [
    APP_TITLE + ' ' + APP_VERSION,
    t('tray.status.systemProxy', {
      state: t(envStore.systemProxy ? 'tray.status.on' : 'tray.status.off'),
    }),
    t('tray.status.tunMode', {
      state: t(kernelApiStore.config.tun.enable ? 'tray.status.on' : 'tray.status.off'),
    }),
    t('tray.status.currentProfile', { name: profilesStore.currentProfile?.name || '-' }),
  ].join('\n')
  const tray = {
    icon: trayIcons,
    useSystemTheme: useAppSettingsStore().app.theme === Theme.Auto,
    title,
    tooltip,
  }

  const [finalTray, finalMenus] = await pluginsStore.onTrayUpdateTrigger(tray, trayMenus)
  const localizedTray = {
    ...finalTray,
    showLabel: i18n.global.t('tray.showMainWindow'),
    restartLabel: i18n.global.t('tray.restart'),
    exitLabel: i18n.global.t('tray.exit'),
  }

  try {
    await UpdateTrayAndMenus(localizedTray, generateUniqueEventsForMenu(finalMenus) as any)
  } catch (error) {
    message.error(error)
  }
}

export const updateTrayAndMenusNow = synchronizeTrayAndMenus
export const updateTrayAndMenus = debounce(synchronizeTrayAndMenus, 500)

eventBus.on('profilesChange', updateTrayAndMenus)

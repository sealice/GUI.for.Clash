import { onUnmounted } from 'vue'

import { EventsOn, ExitApp, RestartApp } from '@/bridge'
import * as Stores from '@/stores'
import { closeGUIWindow, dispatchTrayMenuEvent, exitApp, message, modal, sampleID } from '@/utils'

import CommandView from '@/components/_common/CommandView.vue'

export const handleLaunchApp = async (args: string[]) => {
  const menuEventPrefix = '--tray-menu-event='
  const trayMenuEvent = args.find((arg) => arg.startsWith(menuEventPrefix))?.slice(menuEventPrefix.length)
  if (trayMenuEvent) {
    dispatchTrayMenuEvent(trayMenuEvent)
  }

  const trayHostAction = args.find((arg) => arg.startsWith('--tray-host-action='))?.split('=')[1]
  if (trayHostAction === 'exit') {
    await exitApp(true)
    return
  }
  if (trayHostAction === 'restart') {
    await RestartApp(Stores.useEnvStore().env.isPrivileged)
    return
  }

  const arg = args.find((a) => a.includes('://'))
  if (!arg) return

  let _url
  let _name = sampleID()

  const url = new URL(arg)
  if (
    url.pathname === '//install-config/' ||
    url.hostname === 'install-config' ||
    url.hostname === 'import-remote-profile'
  ) {
    _url = url.searchParams.get('url')
    _name = url.searchParams.get('name') || sampleID()
  } else if (url.pathname.startsWith('//import-remote-profile')) {
    _url = url.searchParams.get('url')
    _name = decodeURIComponent(url.hash).slice(1) || sampleID()
  }

  if (!_url) {
    message.error('URL missing')
    return
  }

  try {
    await Stores.useSubscribesStore().importSubscribe(_name, _url)
    message.success('common.success')
  } catch (error) {
    message.error(error)
  }
}

export const useAppLifecycle = () => {
  const appStore = Stores.useAppStore()
  let commandModal: ReturnType<typeof modal> | undefined

  const offLaunchApp = EventsOn('onLaunchApp', (args: string[]) => {
    if (
      !args?.some(
        (arg) =>
          arg.startsWith('--tray-menu-event=') ||
          arg === '--tray-host-action=restart',
      )
    ) {
      appStore.isGUIInBackground = false
    }
    return handleLaunchApp(args)
  })
  const offGUIHidden = EventsOn('onGUIHidden', () => {
    appStore.isGUIInBackground = true
  })
  const offGUIShown = EventsOn('onGUIShown', () => {
    appStore.isGUIInBackground = false
  })

  const offBeforeExitApp = EventsOn('onBeforeExitApp', async () => {
    await closeGUIWindow()
  })

  const offExitApp = EventsOn('onExitApp', () => exitApp())
  const offTrayHostExitGUI = EventsOn('onTrayHostExitGUI', () => ExitApp())
  const offTrayBackgroundMenuActionComplete = EventsOn(
    'onTrayBackgroundMenuActionComplete',
    () => {
      if (appStore.isGUIInBackground) {
        void closeGUIWindow()
      }
    },
  )

  const handleKeydown = (event: KeyboardEvent) => {
    if (((event.ctrlKey && event.shiftKey) || event.metaKey) && event.code === 'KeyP') {
      event.preventDefault()
      if (event.repeat || commandModal) return

      const m = modal({
        title: 'commands.title',
        maskClosable: true,
        height: '90',
        px: 0,
        py: 0,
        submit: false,
        toolbar: {
          maximize: false,
          minimize: false,
        },
        afterDestroy() {
          commandModal = undefined
        },
      })
      commandModal = m
      m.setContent(CommandView, { close: () => m.close() }).open()
      return
    }

    if (event.key === 'Escape') {
      const closeFn = appStore.modalStack.at(-1)
      closeFn?.()
    }
  }

  window.addEventListener('keydown', handleKeydown)

  onUnmounted(() => {
    offLaunchApp()
    offGUIHidden()
    offGUIShown()
    offBeforeExitApp()
    offExitApp()
    offTrayHostExitGUI()
    offTrayBackgroundMenuActionComplete()
    window.removeEventListener('keydown', handleKeydown)
  })
}

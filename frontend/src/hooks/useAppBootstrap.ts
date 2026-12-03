import { ref } from 'vue'

import { IsStartup } from '@/bridge'
import * as Stores from '@/stores'
import { closeGUIWindow, message, sleep, updateTrayAndMenus } from '@/utils'

import { handleLaunchApp } from './useAppLifecycle'

const MIN_SPLASH_DURATION = 1000

export const useAppBootstrap = () => {
  const loading = ref(true)
  const percent = ref(0)
  const hasError = ref(false)

  const envStore = Stores.useEnvStore()
  const appSettings = Stores.useAppSettingsStore()
  const profilesStore = Stores.useProfilesStore()
  const subscribesStore = Stores.useSubscribesStore()
  const rulesetsStore = Stores.useRulesetsStore()
  const pluginsStore = Stores.usePluginsStore()
  const scheduledTasksStore = Stores.useScheduledTasksStore()
  const kernelApiStore = Stores.useKernelApiStore()

  const showError = (error: unknown) => {
    hasError.value = true
    message.error(error)
  }

  const initialize = async () => {
    await envStore.setupEnv()

    await Promise.all([
      appSettings.setupAppSettings(),
      profilesStore.setupProfiles(),
      subscribesStore.setupSubscribes(),
      rulesetsStore.setupRulesets(),
      pluginsStore.setupPlugins(),
      scheduledTasksStore.setupScheduledTasks(),
    ])

    const launchArgs = envStore.env.launchArgs
    const hostAction = launchArgs.find((arg) =>
      arg.startsWith('--tray-host-action='),
    )
    const isTrayMenuActionStartup = launchArgs.some((arg) =>
      arg.startsWith('--tray-menu-event='),
    )
    const isTrayActionStartup = Boolean(hostAction) || isTrayMenuActionStartup
    if (
      isTrayMenuActionStartup ||
      launchArgs.includes('--window-start-state=minimised')
    ) {
      Stores.useAppStore().isGUIInBackground = true
    }
    await handleLaunchApp(
      launchArgs.filter((arg) => !arg.startsWith('--tray-host-action=')),
    ).catch(showError)

    const startTime = performance.now()
    percent.value = 20

    const isStartup = await IsStartup()
    if (isStartup) {
      await pluginsStore.onStartupTrigger().catch(showError)
    }

    percent.value = 40
    await pluginsStore.onReadyTrigger().catch(showError)

    const duration = performance.now() - startTime
    percent.value = duration < 500 ? 80 : 100

    await sleep(Math.max(0, MIN_SPLASH_DURATION - duration))

    loading.value = false
    await kernelApiStore.initCoreState({ suppressAutoStart: isTrayActionStartup })
    await updateTrayAndMenus().catch(showError)
    if (hostAction) {
      await handleLaunchApp([hostAction]).catch(showError)
    }
    if (isStartup && appSettings.app.minimiseOnStartup && !isTrayActionStartup) {
      await closeGUIWindow().catch(showError)
    }
  }

  initialize().catch(showError)

  return {
    loading,
    percent,
    hasError,
  }
}

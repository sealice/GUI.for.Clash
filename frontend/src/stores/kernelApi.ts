import { defineStore } from 'pinia'
import { computed, ref, watch } from 'vue'

import {
  getConfigs,
  setConfigs,
  getProxies,
  onLogs,
  onMemory,
  onTraffic,
  onConnections,
  initWebsocket,
  destroyWebsocket,
  probeApiAvailability,
  getProviders,
} from '@/api/kernel'
import {
  EventsOn,
  GetTrayHostCorePID,
  ProcessInfo,
  StartCoreProcess,
  StopCoreProcess,
  ReadFile,
  RemoveFile,
} from '@/bridge'
import { CoreLogFilePath, CorePidFilePath, CoreWorkingDirectory } from '@/constant/kernel'
import { Branch } from '@/enums/app'
import { RuleType } from '@/enums/kernel'
import {
  useAppSettingsStore,
  useProfilesStore,
  useLogsStore,
  useEnvStore,
  usePluginsStore,
  useSubscribesStore,
  useRulesetsStore,
} from '@/stores'
import {
  generateConfigFile,
  updateTrayAndMenus,
  updateTrayAndMenusNow,
  getKernelFileName,
  normalizeProxyHost,
  message,
  getKernelRuntimeArgs,
  getKernelRuntimeEnv,
  eventBus,
  sleep,
} from '@/utils'

import type { CoreApiConfig, CoreApiProxy } from '@/types/kernel'

export type ProxyType = 'mixed' | 'http' | 'socks'
export type ProxyEndpoint = {
  schema: 'http' | 'socks5'
  host: string
  port: number
  username: string
  password: string
  proxyType: ProxyType
}

export const useKernelApiStore = defineStore('kernelApi', () => {
  const envStore = useEnvStore()
  const logsStore = useLogsStore()
  const pluginsStore = usePluginsStore()
  const profilesStore = useProfilesStore()
  const subscribesStore = useSubscribesStore()
  const rulesetsStore = useRulesetsStore()
  const appSettingsStore = useAppSettingsStore()

  /** RESTful API */
  const config = ref<CoreApiConfig>({
    port: 0,
    'socks-port': 0,
    'mixed-port': 0,
    'interface-name': '',
    'allow-lan': false,
    mode: '',
    tun: {
      enable: false,
      stack: '',
      device: '',
    },
  })

  const proxies = ref<Record<string, CoreApiProxy>>({})
  let configRefreshId = 0

  const refreshConfig = async () => {
    const refreshId = ++configRefreshId
    const refreshedConfig = await getConfigs()
    if (refreshId === configRefreshId) {
      config.value = refreshedConfig
    }
    return refreshedConfig
  }

  const refreshConfigWithRetry = async (attempts = 3) => {
    let lastError: unknown
    for (let attempt = 0; attempt < attempts; attempt++) {
      try {
        return await refreshConfig()
      } catch (error) {
        lastError = error
        if (attempt + 1 < attempts) await sleep(250)
      }
    }
    throw lastError
  }

  const resetConfig = () => {
    configRefreshId += 1
    config.value.port = 0
    config.value['socks-port'] = 0
    config.value['mixed-port'] = 0
    config.value['interface-name'] = ''
    config.value['allow-lan'] = false
    config.value.mode = ''
    config.value.tun.enable = false
    config.value.tun.stack = ''
    config.value.tun.device = ''
  }

  const updateConfig = async (options: Record<string, any>) => {
    await setConfigs(options)
    await refreshConfig()
  }

  const refreshProviderProxies = async () => {
    const [a, { proxies: b }] = await Promise.all([getProviders(), getProxies()])
    for (const provider in a.providers) {
      if (!b[provider]) {
        for (const proxy of a.providers[provider].proxies) {
          if (!b[proxy.name]) {
            proxy.provider = provider
            b[proxy.name] = proxy
          }
        }
      }
    }
    proxies.value = b
  }

  const refreshProviderProxiesWithRetry = async (attempts = 3) => {
    let lastError: unknown
    for (let attempt = 0; attempt < attempts; attempt++) {
      try {
        await refreshProviderProxies()
        return
      } catch (error) {
        lastError = error
        if (attempt + 1 < attempts) await sleep(250)
      }
    }
    throw lastError
  }

  /* Bridge API */
  const corePid = ref(-1)
  const running = ref(false)
  const starting = ref(false)
  const stopping = ref(false)
  const restarting = ref(false)
  const needRestart = ref(false)
  const coreStateLoading = ref(true)
  let isCoreStartedByThisInstance = false
  let pendingHostCoreState: { running: boolean; pid: number; error?: string } | undefined
  let { promise: coreStoppedPromise, resolve: coreStoppedResolver } = Promise.withResolvers()

  const initCoreState = async (options: { suppressAutoStart?: boolean } = {}) => {
    const { suppressAutoStart = false } = options
    corePid.value = Number(await ReadFile(CorePidFilePath).catch(() => -1))
    const processName = corePid.value === -1 ? '' : await ProcessInfo(corePid.value).catch(() => '')
    running.value = processName.startsWith('mihomo')

    try {
      if (running.value) {
        initWebsocket()
        await refreshRunningCoreData()
        await envStore.updateSystemProxyStatus()
      } else if (appSettingsStore.app.autoStartKernel && !suppressAutoStart) {
        await startCore()
      }
    } finally {
      coreStateLoading.value = false
      const state = pendingHostCoreState
      pendingHostCoreState = undefined
      if (state) {
        void reconcileTrayHostCoreState(state).catch((err) => message.error(err))
      }
    }
  }

  const runCoreProcess = async (isAlpha: boolean, tunEnabled: boolean) => {
    let stopped = false
    let processPid = 0
    const pid = await StartCoreProcess(
      CoreWorkingDirectory + '/' + getKernelFileName(isAlpha),
      getKernelRuntimeArgs(isAlpha),
      async (end, exitedPid) => {
        stopped = true
        const logs = await ReadFile(CoreLogFilePath, { Range: '-4096' }).catch((err) => String(err))
        logs.split('\n').forEach((line) => line && logsStore.recordKernelLog(line))
        end && logsStore.recordKernelLog(end)
        onCoreStopped(exitedPid || processPid || undefined)
      },
      {
        PidFile: CorePidFilePath,
        LogFile: CoreLogFilePath,
        Env: getKernelRuntimeEnv(isAlpha),
      },
    )
    processPid = pid
    while (!stopped) {
      const ok = await probeApiAvailability().catch(() => false)
      if (ok) break
      if (stopped) throw 'Startup failed. Check logs for details.'
      await sleep(500)
    }
    const start = Date.now()
    while (tunEnabled) {
      const config = await refreshConfig().catch(() => null)
      if (config?.tun?.enable) break
      if (Date.now() - start >= 5_000) {
        message.warn('TUN mode startup timed out.')
        break
      }
      await sleep(500)
    }
    const activePid = Number(await ReadFile(CorePidFilePath).catch(() => pid))
    return Number.isSafeInteger(activePid) && activePid > 0 ? activePid : pid
  }

  const refreshRunningCoreData = async () => {
    const [configResult, proxiesResult] = await Promise.allSettled([
      refreshConfigWithRetry(),
      refreshProviderProxiesWithRetry(),
    ])
    if (proxiesResult.status === 'rejected') {
      console.error(proxiesResult.reason)
      message.error(proxiesResult.reason)
    }
    if (configResult.status === 'rejected') throw configResult.reason
  }

  const onCoreStarted = async (pid: number, startedByThisInstance = true) => {
    corePid.value = pid
    running.value = true
    needRestart.value = false
    isCoreStartedByThisInstance = startedByThisInstance
    coreStoppedPromise = new Promise((r) => (coreStoppedResolver = r))

    initWebsocket()
    await refreshRunningCoreData()

    if (appSettingsStore.app.autoSetSystemProxy) {
      await envStore.setSystemProxy().catch((err) => message.error(err))
    }
    if (appSettingsStore.app.autoSetSystemDNS) {
      await envStore.setSystemDNS(true).catch((err) => message.error(err))
    }
    await envStore.updateSystemProxyStatus()

    await pluginsStore.onCoreStartedTrigger()
  }

  const onCoreStopped = async (expectedPid?: number, removePidFile = true) => {
    if (expectedPid && corePid.value !== expectedPid) return
    if (!running.value && corePid.value === -1) return
    const shouldRemovePidFile = !isCoreStartedByThisInstance && removePidFile

    corePid.value = -1
    running.value = false
    needRestart.value = false
    isCoreStartedByThisInstance = false

    destroyWebsocket()

    if (shouldRemovePidFile) await RemoveFile(CorePidFilePath)
    await envStore.updateSystemProxyStatus()
    if (envStore.systemProxy) {
      await envStore.clearSystemProxy().catch((err) => message.error(err))
    }
    if (appSettingsStore.app.autoSetSystemDNS || envStore.systemDNSSet) {
      await envStore.setSystemDNS(false).catch((err) => message.error(err))
    }

    resetConfig()

    await pluginsStore.onCoreStoppedTrigger()

    coreStoppedResolver(null)
  }

  const syncHostCoreState = async (state: { running: boolean; pid: number; error?: string }) => {
    if (state.error) logsStore.recordKernelLog(state.error)
    if (state.running) {
      if (state.pid <= 0) {
        message.error('Tray host reported an invalid core PID.')
        return
      }
      const processName = await ProcessInfo(state.pid).catch(() => '')
      if (!processName.startsWith('mihomo')) {
        message.error(`Tray host core process ${state.pid} is no longer available.`)
        return
      }
      if (running.value && corePid.value === state.pid) {
        await refreshRunningCoreData()
        await envStore.updateSystemProxyStatus()
        return
      }
      if (running.value) await onCoreStopped(corePid.value, false)
      await onCoreStarted(state.pid, false)
      return
    }
    if (running.value) {
      const pid = state.pid || corePid.value
      const processName = pid > 0 ? await ProcessInfo(pid).catch(() => '') : ''
      if (processName.startsWith('mihomo')) return
      await onCoreStopped(pid > 0 ? pid : undefined)
    }
  }

  const reconcileTrayHostCoreState = async (state: {
    running: boolean
    pid: number
    error?: string
  }) => {
    await syncHostCoreState(state)
    await updateTrayAndMenusNow()
  }

  EventsOn('onTrayHostCoreState', (state: { running: boolean; pid: number; error?: string }) => {
    if (coreStateLoading.value) {
      pendingHostCoreState = state
      return
    }
    void reconcileTrayHostCoreState(state).catch((err) => message.error(err))
  })

  const startCore = async () => {
    if (running.value) throw 'The core is already running'

    logsStore.clearKernelLog()

    const { profile: profileID, branch } = appSettingsStore.app.kernel
    const profile = profilesStore.getProfileById(profileID)
    if (!profile) throw 'Choose a profile first'

    starting.value = true
    try {
      await generateConfigFile(profile, (config) =>
        pluginsStore.onBeforeCoreStartTrigger(config, profile),
      )
      const isAlpha = branch === Branch.Alpha
      const pid = await runCoreProcess(isAlpha, profile.tunConfig.enable)
      if (pid && (!running.value || corePid.value !== pid)) await onCoreStarted(pid)
    } finally {
      starting.value = false
    }
  }

  const stopCore = async () => {
    if (!running.value) throw 'The core is not running'

    stopping.value = true
    try {
      await pluginsStore.onBeforeCoreStopTrigger()
      await StopCoreProcess(corePid.value)
      await (isCoreStartedByThisInstance ? coreStoppedPromise : onCoreStopped())
    } finally {
      stopping.value = false
    }
  }

  const syncCoreStateFromTrayHost = async () => {
    if (envStore.env.trayHostManaged) {
      const pid = await GetTrayHostCorePID()
      await syncHostCoreState({ running: pid > 0, pid })
      if (!running.value) await envStore.updateSystemProxyStatus()
      await updateTrayAndMenusNow()
    }
  }

  const startCoreFromTray = async () => {
    await syncCoreStateFromTrayHost()
    if (!running.value) await startCore()
  }

  const stopCoreFromTray = async () => {
    await syncCoreStateFromTrayHost()
    if (running.value) await stopCore()
  }

  const restartCore = async (cleanupTask?: () => Promise<any>) => {
    restarting.value = true
    try {
      await stopCore()
      await cleanupTask?.()
      await startCore()
    } finally {
      needRestart.value = false
      restarting.value = false
    }
  }

  const restartCoreFromTray = async () => {
    await syncCoreStateFromTrayHost()
    if (running.value) await restartCore()
  }

  const getProxyProfileOptions = () => {
    const controller = profilesStore.currentProfile?.advancedConfig['external-controller']?.trim()
    const auth = profilesStore.currentProfile?.advancedConfig.authentication[0]?.trim()
    const rawHost = controller?.startsWith('[')
      ? controller.match(/^\[([^\]]+)\](?::\d+)?$/)?.[1]
      : controller?.slice(0, Math.max(controller.lastIndexOf(':'), 0)) || controller
    const host = normalizeProxyHost(rawHost?.trim() || '')

    if (!auth) return { host, username: '', password: '' }

    const [username, ...passwordParts] = auth.split(':')

    return {
      host,
      username: username || '',
      password: passwordParts.join(':'),
    }
  }

  const getProxyEndpoint = (): ProxyEndpoint | undefined => {
    const { port, 'socks-port': socksPort, 'mixed-port': mixedPort } = config.value
    const { host, username, password } = getProxyProfileOptions()
    let targetPort = 0
    let proxyType: ProxyType | undefined

    if (mixedPort) {
      targetPort = mixedPort
      proxyType = 'mixed'
    } else if (port) {
      targetPort = port
      proxyType = 'http'
    } else if (socksPort) {
      targetPort = socksPort
      proxyType = 'socks'
    } else {
      return undefined
    }

    const schema = proxyType === 'socks' ? 'socks5' : 'http'

    return {
      schema,
      host,
      port: targetPort,
      username,
      password,
      proxyType,
    }
  }

  eventBus.on('profileChange', ({ id }) => {
    if (running.value && id === appSettingsStore.app.kernel.profile) {
      needRestart.value = true
    }
  })

  eventBus.on('subscriptionChange', ({ id }) => {
    if (running.value && profilesStore.currentProfile) {
      const inUse = profilesStore.currentProfile.proxyGroupsConfig.some(
        (group) => group.use.includes(id) || group.proxies.some((proxy) => proxy.type === id),
      )
      if (inUse) {
        needRestart.value = true
      }
    }
  })

  eventBus.on('subscriptionsChange', () => {
    if (running.value && profilesStore.currentProfile) {
      const enabledSubs = subscribesStore.subscribes.flatMap((v) => (v.disabled ? [] : v.id))
      const inUse = profilesStore.currentProfile.proxyGroupsConfig.some(
        (group) =>
          group.use.some((sub) => enabledSubs.includes(sub)) ||
          group.proxies.some((proxy) => enabledSubs.includes(proxy.type)),
      )
      if (inUse) {
        needRestart.value = true
      }
    }
  })

  const collectRulesetIDs = () => {
    if (!profilesStore.currentProfile) return []
    const l1 = Object.keys(profilesStore.currentProfile.dnsConfig['nameserver-policy']).flatMap(
      (v) => (v.startsWith('rule-set:') ? v.slice('rule-set:'.length) : []),
    )
    const l2 = profilesStore.currentProfile.rulesConfig.flatMap((v) =>
      v.type === RuleType.RuleSet ? v.payload : [],
    )
    return [...l1, ...l2]
  }

  eventBus.on('rulesetChange', ({ id }) => {
    if (running.value && profilesStore.currentProfile) {
      const inUse = collectRulesetIDs().includes(id)
      if (inUse) {
        needRestart.value = true
      }
    }
  })

  eventBus.on('rulesetsChange', () => {
    if (running.value && profilesStore.currentProfile) {
      const enabledRulesets = rulesetsStore.rulesets.flatMap((v) => (v.disabled ? [] : v.id))
      const inUse = collectRulesetIDs().some((v) => enabledRulesets.includes(v))
      if (inUse) {
        needRestart.value = true
      }
    }
  })

  watch(needRestart, (v) => {
    if (v && appSettingsStore.app.autoRestartKernel) {
      restartCore()
    }
  })

  const watchSources = computed(() => {
    const source = [
      config.value.mode,
      config.value.tun.enable,
      appSettingsStore.app.kernel.profile,
      profilesStore.currentProfile?.name,
    ]
    if (!appSettingsStore.app.addGroupToMenu) return source.join('')

    const { unAvailable, sortByDelay } = appSettingsStore.app.kernel

    const proxySignature = Object.values(proxies.value)
      .map((group) => group.name + group.now)
      .sort()
      .join()

    return source.concat([proxySignature, unAvailable, sortByDelay]).join('')
  })

  watch([watchSources, running], updateTrayAndMenus)

  return {
    startCore,
    startCoreFromTray,
    stopCore,
    stopCoreFromTray,
    restartCore,
    restartCoreFromTray,
    syncTrayStateFromHost: syncCoreStateFromTrayHost,
    initCoreState,
    pid: corePid,
    running,
    starting,
    stopping,
    restarting,
    needRestart,
    coreStateLoading,
    config,
    proxies,
    refreshConfig,
    updateConfig,
    refreshProviderProxies,
    getProxyEndpoint,

    onLogs,
    onMemory,
    onTraffic,
    onConnections,
  }
})

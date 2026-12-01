import * as Bridge from '@wails/go/bridge/App'
import { EventsOn, EventsOff } from '@wails/runtime/runtime'

import { sampleID } from '@/utils'

interface ExecOptions {
  PidFile?: string
  LogFile?: string
  Env?: Record<string, any>
  StopOutputKeyword?: string
  WorkingDirectory?: string
  env?: Record<string, any>
  stopOutputKeyword?: string
}

const mergeExecOptions = (options: ExecOptions) => {
  const mergedExecOpts = {
    PidFile: options.PidFile ?? '',
    LogFile: options.LogFile ?? '',
    Env: options.Env ?? options.env ?? {},
    StopOutputKeyword: options.StopOutputKeyword ?? options.stopOutputKeyword ?? '',
    WorkingDirectory: options.WorkingDirectory ?? '',
  }
  return mergedExecOpts
}

export const Exec = async (path: string, args: string[], options: ExecOptions = {}) => {
  const { flag, data } = await Bridge.Exec(path, args, mergeExecOptions(options))
  if (!flag) {
    throw data
  }
  return data
}

export const ExecBackground = async (
  path: string,
  args: string[] = [],
  onOut?: (out: string) => void,
  onEnd?: (out: string) => void,
  options: ExecOptions = {},
) => {
  const outEvent = (onOut && sampleID()) || ''
  const endEvent = (onEnd && sampleID()) || (outEvent && sampleID()) || ''

  const { flag, data } = await Bridge.ExecBackground(
    path,
    args,
    outEvent,
    endEvent,
    mergeExecOptions(options),
  )
  if (!flag) {
    throw data
  }

  if (outEvent) {
    EventsOn(outEvent, onOut!)
  }

  if (endEvent) {
    EventsOn(endEvent, (data: any) => {
      outEvent && EventsOff(outEvent)
      EventsOff(endEvent)
      onEnd?.(data)
    })
  }

  return Number(data)
}

export const StartCoreProcess = async (
  path: string,
  args: string[],
  onEnd: (output?: string, pid?: number) => void,
  options: ExecOptions = {},
) => {
  const endEvent = sampleID()
  const handleEnd = (output?: string, pid?: number) => {
    EventsOff(endEvent)
    onEnd(output, pid)
  }
  EventsOn(endEvent, handleEnd)

  try {
    const { flag, data } = await Bridge.StartCoreProcess(
      path,
      args,
      endEvent,
      mergeExecOptions(options),
    )
    if (!flag) {
      throw data
    }
    return Number(data)
  } catch (error) {
    EventsOff(endEvent)
    throw error
  }
}

export const ProcessInfo = async (pid: number) => {
  const { flag, data } = await Bridge.ProcessInfo(pid)
  if (!flag) {
    throw data
  }
  return data
}

export const ProcessMemory = async (pid: number) => {
  const { flag, data } = await Bridge.ProcessMemory(pid)
  if (!flag) {
    throw data
  }
  return Number(data)
}

export const KillProcess = async (pid: number, timeout = 10) => {
  const { flag, data } = await Bridge.KillProcess(pid, timeout)
  if (!flag) {
    throw data
  }
  return data
}

export const StopCoreProcess = async (pid: number, timeout = 10) => {
  const { flag, data } = await Bridge.StopCoreProcess(pid, timeout)
  if (!flag) {
    throw data
  }
  return data
}

export const GetTrayHostCorePID = async () => {
  const { flag, data } = await Bridge.GetTrayHostCorePID()
  if (!flag) {
    throw data
  }
  const pid = Number(data)
  if (!Number.isSafeInteger(pid) || pid < 0) {
    throw new Error(`Tray host returned an invalid core PID: ${data}`)
  }
  return pid
}

import type { StorybookConfig } from '@storybook/react-vite'
import type { PluginOption } from 'vite'
import { mockApiPlugin, mockApiPluginName, runtimeConfigPlugin, runtimeConfigPluginName, type MockModules } from './mock/server.js'

export interface DashboardStorybookOptions {
  stories?: StorybookConfig['stories']
  mocks?: MockModules
  viteConfigPath?: string
}

function isManagedMockPlugin(p: PluginOption): boolean {
  if (!p || typeof p !== 'object' || !('name' in p)) return false
  return p.name === runtimeConfigPluginName || p.name === mockApiPluginName
}

async function stripManagedMockPlugins(plugins: PluginOption[] = []): Promise<PluginOption[]> {
  const out: PluginOption[] = []
  for (const entry of plugins) {
    const resolved = await entry
    if (Array.isArray(resolved)) {
      out.push(await stripManagedMockPlugins(resolved))
    } else if (!isManagedMockPlugin(resolved)) {
      out.push(resolved)
    }
  }
  return out
}

// createStorybookConfig wires the in-memory mock gateway and runtime config into Storybook,
// forwarding deployment module mocks and ids so out-of-tree stories render enabled modules.
export function createStorybookConfig(options: DashboardStorybookOptions = {}): StorybookConfig {
  const { stories = ['../src/**/*.stories.tsx'], mocks, viteConfigPath } = options
  return {
    framework: viteConfigPath
      ? { name: '@storybook/react-vite', options: { builder: { viteConfigPath } } }
      : '@storybook/react-vite',
    stories,
    viteFinal: async (config) => ({
      ...config,
      plugins: [
        ...(await stripManagedMockPlugins(config.plugins)),
        mockApiPlugin(mocks),
        runtimeConfigPlugin(undefined, mocks?.ids),
      ],
    }),
  }
}

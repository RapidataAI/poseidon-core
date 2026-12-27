import type { Preview } from '@storybook/react-vite'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import '@fontsource-variable/jetbrains-mono'
import '@fontsource-variable/inter/opsz.css'
import { TooltipProvider } from '@/components/ui/tooltip'
import { applyFonts, SANS_OPTIONS, type SansFont } from '@/lib/fonts'
import { allThemes, applyTheme } from '@/lib/theme'
import '../src/index.css'
import '@/modules/install'

const preview: Preview = {
  globalTypes: {
    theme: {
      description: 'Dashboard theme',
      toolbar: {
        icon: 'paintbrush',
        items: allThemes().map((t) => ({ value: t.id, title: t.label })),
        dynamicTitle: true,
      },
    },
    font: {
      description: 'Sans font',
      toolbar: {
        icon: 'paragraph',
        items: SANS_OPTIONS.map((f) => ({ value: f.value, title: f.label })),
        dynamicTitle: true,
      },
    },
  },
  initialGlobals: { theme: 'tide-dark', font: 'system' },
  parameters: {
    layout: 'fullscreen',
    viewport: {
      options: {
        phone: { name: 'Phone', styles: { width: '375px', height: '740px' } },
        tablet: { name: 'Tablet', styles: { width: '768px', height: '1024px' } },
        laptop: { name: 'Laptop', styles: { width: '1280px', height: '800px' } },
      },
    },
  },
  decorators: [
    (Story, { globals, parameters }) => {
      applyTheme(globals.theme as string)
      applyFonts(globals.font as SansFont)
      const client = new QueryClient({ defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false } } })
      return (
        <QueryClientProvider client={client}>
          <MemoryRouter initialEntries={[parameters.route ?? '/']}>
            <TooltipProvider delayDuration={300}>
              <div className="min-h-screen bg-background text-foreground">
                {parameters.path ? (
                  <Routes>
                    <Route path={parameters.path} element={<Story />} />
                  </Routes>
                ) : (
                  <Story />
                )}
              </div>
            </TooltipProvider>
          </MemoryRouter>
        </QueryClientProvider>
      )
    },
  ],
}

export default preview

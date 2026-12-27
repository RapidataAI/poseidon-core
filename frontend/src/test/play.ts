import { userEvent, within } from 'storybook/test'

export async function clickTrigger({ canvasElement }: { canvasElement: HTMLElement }, name: RegExp | string = 'Open') {
  await userEvent.click(await within(canvasElement).findByRole('button', { name }))
}

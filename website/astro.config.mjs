import { defineConfig } from 'astro/config';
import starlight from '@astrojs/starlight';
import starlightLinksValidator from 'starlight-links-validator';

const site = process.env.DOCS_SITE || 'https://poseidon.codes';
const base = process.env.DOCS_BASE || '/';

export default defineConfig({
  site,
  base,
  redirects: {
    '/self-host/deployment-repo': '/self-host/kubernetes-helm/',
  },
  integrations: [
    starlight({
      title: 'Poseidon',
      description:
        'Kubernetes-native orchestration for engineering agents. One isolated pod per task, versioned org context, and approval-gated write runs.',
      logo: {
        src: './src/assets/logo.svg',
      },
      favicon: '/favicon.svg',
      social: [
        {
          icon: 'github',
          label: 'GitHub',
          href: 'https://github.com/RapidataAI/poseidon-core',
        },
      ],
      customCss: ['./src/styles/custom.css'],
      components: {
        Header: './src/components/Header.astro',
        PageTitle: './src/components/PageTitle.astro',
        Footer: './src/components/Footer.astro',
      },
      plugins: [starlightLinksValidator({ errorOnRelativeLinks: false })],
      sidebar: [
        {
          label: 'Start Here',
          items: [
            { slug: 'start/why-poseidon' },
            { slug: 'start/how-it-works' },
            { slug: 'start/quickstart' },
            { slug: 'start/faq' },
          ],
        },
        {
          label: 'Self-Host',
          items: [
            { slug: 'self-host/kubernetes-helm' },
            { slug: 'self-host/solo-homelab' },
            { slug: 'self-host/org-image' },
            { slug: 'self-host/github' },
          ],
        },
        {
          label: 'Core Concepts',
          items: [
            { slug: 'concepts/vessels-and-chats' },
            { slug: 'concepts/identity-and-access' },
            { slug: 'concepts/packs-and-context' },
            { slug: 'concepts/write-runs' },
            { slug: 'concepts/fleets-and-splits' },
            { slug: 'concepts/harnesses-and-modules' },
          ],
        },
        {
          label: 'Working with Poseidon',
          items: [
            { slug: 'guides/from-prompt-to-pr' },
            { slug: 'guides/packs-runs-and-fleets' },
          ],
        },
        {
          label: 'Extending Poseidon',
          items: [
            { slug: 'extend/extending-poseidon' },
            { slug: 'extend/local-development' },
          ],
        },
        {
          label: 'Reference',
          items: [
            { slug: 'reference/security-and-architecture' },
            { slug: 'reference/glossary' },
          ],
        },
        {
          label: 'Project',
          items: [
            {
              label: 'Contributing',
              link: 'https://github.com/RapidataAI/poseidon-core/blob/main/CONTRIBUTING.md',
            },
            {
              label: 'Security Policy',
              link: 'https://github.com/RapidataAI/poseidon-core/blob/main/SECURITY.md',
            },
            {
              label: 'Releases',
              link: 'https://github.com/RapidataAI/poseidon-core/releases',
            },
          ],
        },
      ],
    }),
  ],
});

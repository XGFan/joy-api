const docs = document.querySelector('rapi-doc');
const style = getComputedStyle(document.documentElement);
function applyTheme() {
  docs.setAttribute('theme', style.colorScheme);
  for (const [attr, token] of Object.entries({
    'primary-color': 'accent', 'bg-color': 'bg', 'text-color': 'fg',
    'nav-bg-color': 'bg-subtle', 'nav-text-color': 'fg',
    'regular-font': 'font-sans', 'mono-font': 'font-mono'
  })) docs.setAttribute(attr, style.getPropertyValue('--joy-' + token).trim());
}
applyTheme();
matchMedia('(prefers-color-scheme: dark)').addEventListener('change', applyTheme);

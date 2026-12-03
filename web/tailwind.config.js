/** @type {import('tailwindcss').Config} */
export default {
  darkMode: ['selector', '[data-night="true"]'],
  content: [
    './entries/**/*.{html,tsx,ts}',
    './src/**/*.{tsx,ts,css}',
  ],
  theme: {
    extend: {},
  },
  plugins: [],
}

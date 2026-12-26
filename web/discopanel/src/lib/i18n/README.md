# Frontend translations

English is the default and the only registered language. The static frontend reads
`VITE_LOCALE` at build time. It tries the full language tag, then the base language,
then English. The same locale controls the document language and date formatting.

## Add a message

Add a property to `en.ts` and import `messages` from `$lib/i18n`. Use a function for
dynamic text. Keep the whole sentence and its plural forms together so translators
can change word order. For example, render `{messages.unsavedCount(count)}`.

Keep API values, routes, shortcut keys and configuration examples unchanged.
Render user input and messages from the server as plain text.

## Add a language

1. Create a file next to `en.ts`. Import `Catalog` with `import type` from `./index`.
   Export an object that `satisfies Partial<Catalog>`. Missing entries use English.
2. Register the object in `catalogs` in `index.ts` under its BCP 47 tag.
3. Set `VITE_LOCALE` to that tag and rebuild the frontend. The app resolves the language
   once so labels created when modules load agree with component text.

For protobuf enums, add an `enumText` entry under the fully qualified enum and value
name, such as `discopanel.v1.ServerStatus.SERVER_STATUS_RUNNING`. Override `label`,
`desc` or both. The descriptor supplies missing fields and the machine name.

After generating the protobuf bindings, run `npm run test:i18n`, `npm run check`
and `npm run build` from the frontend directory.

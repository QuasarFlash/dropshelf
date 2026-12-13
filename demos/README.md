# Built-in demo drops

Each drop lives in [sites](sites). Its directory name is the part of its address after
`demo-`. For example, edit [sites/quiz](sites/quiz) to change `demo-quiz`.

- [catalogue.json](catalogue.json) lists the install order, titles, required features, starting
  documents and prompts. List each site's cross-links under `related`. Every site gets a
  link back to Welcome when available. Keep Welcome last so it can list the available examples.
- [shared](shared) holds the fonts, licences, navigation and **Explore this demo** panel.
  The `shared` list on a catalogue entry adds optional files such as the QR code library.
- [sites/welcome](sites/welcome) holds the gallery cards, tours and preview images. Each card
  uses a WebP named after its demo directory.

[embed.go](embed.go) packages the files when the installer runs. It builds the downloadable
`starter.zip` before adding the panel. Keep generated archives out of the source directories.
Use `data-demo="quiz"` on a link to open the quiz in the dashboard. The installer supplies
the addresses for the current instance.

Run `go test ./demos` from the repository root to check the archives. On a fresh development
stack, `make compose-dex` installs the complete gallery. Open
[Welcome](http://drop.localhost:8080/drops/demo-welcome) after signing in.

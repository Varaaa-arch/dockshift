import { Button } from "@/components/ui/button"

function App() {
  return (
    <main className="flex min-h-screen items-center justify-center">
      <div className="space-y-4">
        <h1 className="text-4xl font-bold">
          DockShift
        </h1>

        <p className="text-muted-foreground">
          Self-hosted Docker deployment control plane.
        </p>

        <div className="flex gap-2">
          <Button>Deploy</Button>
          <Button variant="outline">View Logs</Button>
        </div>
      </div>
    </main>
  )
}

export default App

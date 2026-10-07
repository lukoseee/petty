import { useMe } from '../api/hooks'

export function Home() {
  const me = useMe()
  return <div className="p-8">Signed in as {me.data?.email}</div>
}

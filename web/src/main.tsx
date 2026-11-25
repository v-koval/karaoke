import { createRoot } from 'react-dom/client'
import { APP_NAME } from './scaffold'

createRoot(document.getElementById('root')!).render(<main>{APP_NAME}</main>)
